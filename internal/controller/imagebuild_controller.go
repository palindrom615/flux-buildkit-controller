package controller

import (
	"context"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/palindrom615/flux-buildkit-controller/api/v1alpha1"
	"github.com/palindrom615/flux-buildkit-controller/internal/builder"
)

const (
	sourceRefIndexKey        = ".metadata.sourceRef"
	defaultRequeueDependency = 30 * time.Second
)

// ArtifactFetcher downloads and extracts a Flux source artifact tarball into destDir.
type ArtifactFetcher interface {
	FetchAndExtract(ctx context.Context, artifactURL, expectedDigest, destDir string) error
}

type activeBuild struct {
	revision   string
	cancel     context.CancelFunc
	superseded atomic.Bool
}

// ImageBuildReconciler reconciles an ImageBuild object.
type ImageBuildReconciler struct {
	client.Client
	Scheme            *runtime.Scheme
	EventRecorder     events.EventRecorder
	Fetcher           ArtifactFetcher
	Builder           builder.Builder
	RequeueDependency time.Duration

	mu           sync.Mutex
	activeBuilds map[types.NamespacedName]*activeBuild
}

// +kubebuilder:rbac:groups=buildkit.contrib.fluxcd.io,resources=imagebuilds,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=buildkit.contrib.fluxcd.io,resources=imagebuilds/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=buildkit.contrib.fluxcd.io,resources=imagebuilds/finalizers,verbs=update
// +kubebuilder:rbac:groups=source.toolkit.fluxcd.io,resources=gitrepositories;ocirepositories;buckets,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch

func (r *ImageBuildReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var obj v1alpha1.ImageBuild
	if err := r.Get(ctx, req.NamespacedName, &obj); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if obj.Spec.Suspend {
		logger.Info("reconciliation is suspended")
		return ctrl.Result{}, nil
	}

	requeueDep := r.RequeueDependency
	if requeueDep <= 0 {
		requeueDep = defaultRequeueDependency
	}

	src, err := r.getSource(ctx, &obj)
	if err != nil {
		if apierrors.IsNotFound(err) {
			msg := fmt.Sprintf("Flux source %s/%s not found", obj.Spec.SourceRef.Kind, obj.Spec.SourceRef.Name)
			r.setCondition(&obj, v1alpha1.ReadyCondition, metav1.ConditionFalse, v1alpha1.SourceNotReadyReason, msg)
			_ = r.Status().Update(ctx, &obj)
			return ctrl.Result{RequeueAfter: requeueDep}, nil
		}
		return ctrl.Result{}, fmt.Errorf("get Flux source: %w", err)
	}

	art := src.GetArtifact()
	if art == nil || art.URL == "" {
		msg := fmt.Sprintf("Flux source %s/%s does not have a ready artifact yet", obj.Spec.SourceRef.Kind, obj.Spec.SourceRef.Name)
		r.setCondition(&obj, v1alpha1.ReadyCondition, metav1.ConditionFalse, v1alpha1.SourceNotReadyReason, msg)
		_ = r.Status().Update(ctx, &obj)
		return ctrl.Result{RequeueAfter: requeueDep}, nil
	}

	requestedAt := obj.Annotations[v1alpha1.ReconcileRequestAnnotation]
	forceRebuild := requestedAt != "" && requestedAt != obj.Status.LastHandledReconcileAt

	alreadyBuilt := obj.Status.LastBuiltRevision == art.Revision &&
		obj.Status.ObservedGeneration == obj.Generation &&
		apimeta.IsStatusConditionTrue(obj.Status.Conditions, v1alpha1.ReadyCondition)

	if alreadyBuilt && !forceRebuild {
		return ctrl.Result{RequeueAfter: obj.Spec.Interval.Duration}, nil
	}

	if obj.Spec.Image == "" {
		msg := "spec.image must not be empty"
		r.markFailed(ctx, &obj, v1alpha1.ConfigInvalidReason, msg, requestedAt)
		return ctrl.Result{RequeueAfter: obj.Spec.Interval.Duration}, nil
	}

	tagData := builder.NewTagData(art.Revision, obj.Name, obj.Namespace)
	tags, err := builder.RenderTags(obj.Spec.Tags, tagData)
	if err != nil {
		r.markFailed(ctx, &obj, v1alpha1.ConfigInvalidReason, err.Error(), requestedAt)
		return ctrl.Result{RequeueAfter: obj.Spec.Interval.Duration}, nil
	}

	// Mark build in progress.
	obj.Status.ObservedGeneration = obj.Generation
	obj.Status.LastAttemptedRevision = art.Revision
	r.setCondition(&obj, v1alpha1.ReconcilingCondition, metav1.ConditionTrue, v1alpha1.BuildingReason, fmt.Sprintf("Building revision %s", art.Revision))
	r.setCondition(&obj, v1alpha1.ReadyCondition, metav1.ConditionFalse, v1alpha1.BuildingReason, fmt.Sprintf("Building revision %s", art.Revision))
	if err := r.Status().Update(ctx, &obj); err != nil {
		return ctrl.Result{}, fmt.Errorf("update status before build: %w", err)
	}

	buildCtx, cancel := context.WithTimeout(ctx, obj.GetTimeout())
	defer cancel()

	var ab *activeBuild
	if obj.ShouldCancelInProgress() {
		ab = r.registerActiveBuild(req.NamespacedName, art.Revision, cancel)
		defer r.clearActiveBuild(req.NamespacedName, ab)
	}

	tmpDir, err := os.MkdirTemp("", "flux-buildkit-src-*")
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("create temp source dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	start := time.Now()

	if err := r.Fetcher.FetchAndExtract(buildCtx, art.URL, art.Digest, tmpDir); err != nil {
		if ab != nil && ab.superseded.Load() {
			return r.handleSuperseded(ctx, &obj, art.Revision)
		}
		r.markFailed(ctx, &obj, v1alpha1.ArtifactFailedReason, err.Error(), requestedAt)
		return ctrl.Result{}, fmt.Errorf("fetch artifact: %w", err)
	}

	buildReq, err := r.prepareBuildRequest(buildCtx, &obj, tmpDir, tags)
	if err != nil {
		r.markFailed(ctx, &obj, v1alpha1.ConfigInvalidReason, err.Error(), requestedAt)
		return ctrl.Result{}, err
	}

	result, err := r.Builder.Build(buildCtx, buildReq)
	if err != nil {
		if ab != nil && ab.superseded.Load() {
			return r.handleSuperseded(ctx, &obj, art.Revision)
		}
		r.markFailed(ctx, &obj, v1alpha1.BuildFailedReason, err.Error(), requestedAt)
		return ctrl.Result{}, err
	}

	duration := time.Since(start).Round(time.Millisecond)
	primaryImage := ""
	if len(result.Images) > 0 {
		primaryImage = result.Images[0]
	}

	if obj.Spec.OutputConfigMap != nil {
		if err := r.syncOutputConfigMap(ctx, &obj, tags, primaryImage, result.Digest); err != nil {
			r.markFailed(ctx, &obj, v1alpha1.BuildFailedReason, fmt.Sprintf("update outputConfigMap: %v", err), requestedAt)
			return ctrl.Result{}, err
		}
	}

	obj.Status.ObservedGeneration = obj.Generation
	obj.Status.LastHandledReconcileAt = requestedAt
	obj.Status.LastBuiltRevision = art.Revision
	obj.Status.LastBuiltImage = primaryImage
	obj.Status.LastBuiltDigest = result.Digest
	obj.Status.LastBuiltTags = tags
	obj.Status.LastBuildDuration = &metav1.Duration{Duration: duration}

	apimeta.RemoveStatusCondition(&obj.Status.Conditions, v1alpha1.ReconcilingCondition)
	msg := fmt.Sprintf("Built %s (%s) in %s", primaryImage, art.Revision, duration)
	r.setCondition(&obj, v1alpha1.ReadyCondition, metav1.ConditionTrue, v1alpha1.BuildSucceededReason, msg)

	if err := r.Status().Update(ctx, &obj); err != nil {
		return ctrl.Result{}, fmt.Errorf("update status after build: %w", err)
	}

	if r.EventRecorder != nil {
		r.EventRecorder.Eventf(&obj, nil, corev1.EventTypeNormal, v1alpha1.BuildSucceededReason, "Build", "%s", msg)
	}

	logger.Info("image build succeeded", "image", primaryImage, "digest", result.Digest, "revision", art.Revision, "duration", duration)
	return ctrl.Result{RequeueAfter: obj.Spec.Interval.Duration}, nil
}

func (r *ImageBuildReconciler) getSource(ctx context.Context, obj *v1alpha1.ImageBuild) (sourcev1.Source, error) {
	ns := obj.Spec.SourceRef.Namespace
	if ns == "" {
		ns = obj.Namespace
	}
	key := types.NamespacedName{Namespace: ns, Name: obj.Spec.SourceRef.Name}

	switch obj.Spec.SourceRef.Kind {
	case sourcev1.GitRepositoryKind:
		var src sourcev1.GitRepository
		if err := r.Get(ctx, key, &src); err != nil {
			return nil, err
		}
		return &src, nil
	case sourcev1.OCIRepositoryKind:
		var src sourcev1.OCIRepository
		if err := r.Get(ctx, key, &src); err != nil {
			return nil, err
		}
		return &src, nil
	case sourcev1.BucketKind:
		var src sourcev1.Bucket
		if err := r.Get(ctx, key, &src); err != nil {
			return nil, err
		}
		return &src, nil
	default:
		return nil, fmt.Errorf("unsupported sourceRef.kind %q", obj.Spec.SourceRef.Kind)
	}
}

func (r *ImageBuildReconciler) prepareBuildRequest(ctx context.Context, obj *v1alpha1.ImageBuild, sourceDir string, tags []string) (builder.BuildRequest, error) {
	req := builder.BuildRequest{
		SourceDir:        sourceDir,
		Context:          obj.Spec.Context,
		Dockerfile:       obj.Spec.Dockerfile,
		Target:           obj.Spec.Target,
		Platforms:        obj.Spec.Platforms,
		BuildArgs:        obj.Spec.BuildArgs,
		Image:            obj.Spec.Image,
		Tags:             tags,
		Push:             obj.ShouldPush(),
		InsecureRegistry: obj.Spec.InsecureRegistry,
	}

	if obj.Spec.Cache != nil {
		req.CacheFrom = obj.Spec.Cache.From
		req.CacheTo = obj.Spec.Cache.To
	}

	if obj.Spec.RegistryAuthSecretRef != nil && obj.Spec.RegistryAuthSecretRef.Name != "" {
		var secret corev1.Secret
		key := types.NamespacedName{Namespace: obj.Namespace, Name: obj.Spec.RegistryAuthSecretRef.Name}
		if err := r.Get(ctx, key, &secret); err != nil {
			return req, fmt.Errorf("get registryAuthSecretRef %s: %w", key.Name, err)
		}
		if data, ok := secret.Data[corev1.DockerConfigJsonKey]; ok && len(data) > 0 {
			req.DockerConfigJSON = data
		} else if data, ok := secret.Data["config.json"]; ok && len(data) > 0 {
			req.DockerConfigJSON = data
		} else {
			return req, fmt.Errorf("secret %s is missing %s or config.json key", key.Name, corev1.DockerConfigJsonKey)
		}
	}

	if obj.Spec.BuildKit != nil {
		req.BuildKitAddress = obj.Spec.BuildKit.Address
		req.BuildKitServerName = obj.Spec.BuildKit.ServerName
		if obj.Spec.BuildKit.TLSSecretRef != nil && obj.Spec.BuildKit.TLSSecretRef.Name != "" {
			var secret corev1.Secret
			key := types.NamespacedName{Namespace: obj.Namespace, Name: obj.Spec.BuildKit.TLSSecretRef.Name}
			if err := r.Get(ctx, key, &secret); err != nil {
				return req, fmt.Errorf("get buildkit tlsSecretRef %s: %w", key.Name, err)
			}
			req.CACertPEM = secret.Data["ca.crt"]
			req.ClientCertPEM = secret.Data["tls.crt"]
			req.ClientKeyPEM = secret.Data["tls.key"]
		}
	}

	return req, nil
}

func (r *ImageBuildReconciler) syncOutputConfigMap(ctx context.Context, obj *v1alpha1.ImageBuild, tags []string, primaryImage, digest string) error {
	out := obj.Spec.OutputConfigMap
	if out.Name == "" || out.Key == "" {
		return fmt.Errorf("outputConfigMap.name and outputConfigMap.key must be set")
	}

	var value string
	switch out.Field {
	case "", "tag":
		if len(tags) > 0 {
			value = tags[0]
		}
	case "image":
		value = primaryImage
	case "digest":
		value = digest
	default:
		return fmt.Errorf("unsupported outputConfigMap.field %q", out.Field)
	}

	var cm corev1.ConfigMap
	key := types.NamespacedName{Namespace: obj.Namespace, Name: out.Name}
	err := r.Get(ctx, key, &cm)
	if apierrors.IsNotFound(err) {
		cm = corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Name:      out.Name,
				Namespace: obj.Namespace,
			},
			Data: map[string]string{
				out.Key: value,
			},
		}
		return r.Create(ctx, &cm)
	}
	if err != nil {
		return err
	}

	patch := client.MergeFrom(cm.DeepCopy())
	if cm.Data == nil {
		cm.Data = make(map[string]string)
	}
	cm.Data[out.Key] = value
	return r.Patch(ctx, &cm, patch)
}

func (r *ImageBuildReconciler) markFailed(ctx context.Context, obj *v1alpha1.ImageBuild, reason, message, requestedAt string) {
	obj.Status.ObservedGeneration = obj.Generation
	if requestedAt != "" {
		obj.Status.LastHandledReconcileAt = requestedAt
	}
	apimeta.RemoveStatusCondition(&obj.Status.Conditions, v1alpha1.ReconcilingCondition)
	r.setCondition(obj, v1alpha1.ReadyCondition, metav1.ConditionFalse, reason, message)
	_ = r.Status().Update(ctx, obj)
	if r.EventRecorder != nil {
		r.EventRecorder.Eventf(obj, nil, corev1.EventTypeWarning, reason, "Build", "%s", message)
	}
}

func (r *ImageBuildReconciler) setCondition(obj *v1alpha1.ImageBuild, condType string, status metav1.ConditionStatus, reason, message string) {
	apimeta.SetStatusCondition(&obj.Status.Conditions, metav1.Condition{
		Type:               condType,
		Status:             status,
		ObservedGeneration: obj.Generation,
		Reason:             reason,
		Message:            message,
	})
}

func sourceIndexValue(kind, namespace, name string) string {
	return fmt.Sprintf("%s/%s/%s", kind, namespace, name)
}

func (r *ImageBuildReconciler) registerActiveBuild(key types.NamespacedName, revision string, cancel context.CancelFunc) *activeBuild {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.activeBuilds == nil {
		r.activeBuilds = make(map[types.NamespacedName]*activeBuild)
	}
	ab := &activeBuild{
		revision: revision,
		cancel:   cancel,
	}
	r.activeBuilds[key] = ab
	return ab
}

func (r *ImageBuildReconciler) clearActiveBuild(key types.NamespacedName, ab *activeBuild) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cur, ok := r.activeBuilds[key]; ok && cur == ab {
		delete(r.activeBuilds, key)
	}
}

func (r *ImageBuildReconciler) cancelIfSuperseded(key types.NamespacedName, newRevision string) {
	if newRevision == "" {
		return
	}
	r.mu.Lock()
	ab := r.activeBuilds[key]
	r.mu.Unlock()
	if ab != nil && ab.revision != newRevision {
		ab.superseded.Store(true)
		ab.cancel()
	}
}

func (r *ImageBuildReconciler) handleSuperseded(ctx context.Context, obj *v1alpha1.ImageBuild, revision string) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	msg := fmt.Sprintf("Canceled build for revision %s because a newer revision arrived", revision)
	logger.Info(msg)
	r.setCondition(obj, v1alpha1.ReadyCondition, metav1.ConditionFalse, v1alpha1.BuildCanceledReason, msg)
	_ = r.Status().Update(ctx, obj)
	if r.EventRecorder != nil {
		r.EventRecorder.Eventf(obj, nil, corev1.EventTypeNormal, v1alpha1.BuildCanceledReason, "Build", "%s", msg)
	}
	return ctrl.Result{Requeue: true}, nil
}

func (r *ImageBuildReconciler) requestsForSource(kind string) handler.MapFunc {
	return func(ctx context.Context, obj client.Object) []reconcile.Request {
		newRev := ""
		if src, ok := obj.(sourcev1.Source); ok && src.GetArtifact() != nil {
			newRev = src.GetArtifact().Revision
		}

		var list v1alpha1.ImageBuildList
		if err := r.List(ctx, &list, client.MatchingFields{
			sourceRefIndexKey: sourceIndexValue(kind, obj.GetNamespace(), obj.GetName()),
		}); err != nil {
			return nil
		}

		reqs := make([]reconcile.Request, 0, len(list.Items))
		for _, item := range list.Items {
			key := types.NamespacedName{
				Namespace: item.Namespace,
				Name:      item.Name,
			}
			if item.ShouldCancelInProgress() {
				r.cancelIfSuperseded(key, newRev)
			}
			reqs = append(reqs, reconcile.Request{NamespacedName: key})
		}
		return reqs
	}
}

// SetupWithManager sets up the controller with the Manager and registers Flux source watches.
func (r *ImageBuildReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &v1alpha1.ImageBuild{}, sourceRefIndexKey, func(rawObj client.Object) []string {
		ib := rawObj.(*v1alpha1.ImageBuild)
		ns := ib.Spec.SourceRef.Namespace
		if ns == "" {
			ns = ib.Namespace
		}
		return []string{sourceIndexValue(ib.Spec.SourceRef.Kind, ns, ib.Spec.SourceRef.Name)}
	}); err != nil {
		return err
	}

	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.ImageBuild{}).
		Watches(&sourcev1.GitRepository{}, handler.EnqueueRequestsFromMapFunc(r.requestsForSource(sourcev1.GitRepositoryKind))).
		Watches(&sourcev1.OCIRepository{}, handler.EnqueueRequestsFromMapFunc(r.requestsForSource(sourcev1.OCIRepositoryKind))).
		Watches(&sourcev1.Bucket{}, handler.EnqueueRequestsFromMapFunc(r.requestsForSource(sourcev1.BucketKind))).
		Complete(r)
}

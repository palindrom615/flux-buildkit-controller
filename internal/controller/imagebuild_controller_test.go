package controller

import (
	"context"
	"testing"
	"time"

	meta "github.com/fluxcd/pkg/apis/meta"
	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/palindrom615/flux-buildkit-controller/api/v1alpha1"
	"github.com/palindrom615/flux-buildkit-controller/internal/builder"
)

type fakeFetcher struct {
	calls int
	err   error
}

func (f *fakeFetcher) FetchAndExtract(_ context.Context, _, _, _ string) error {
	f.calls++
	return f.err
}

type fakeBuilder struct {
	calls   int
	lastReq builder.BuildRequest
	result  *builder.BuildResult
	err     error
}

func (b *fakeBuilder) Build(_ context.Context, req builder.BuildRequest) (*builder.BuildResult, error) {
	b.calls++
	b.lastReq = req
	if b.err != nil {
		return nil, b.err
	}
	if b.result != nil {
		return b.result, nil
	}
	return &builder.BuildResult{
		Digest: "sha256:abcdef123456",
		Images: []string{req.Image + ":" + req.Tags[0]},
	}, nil
}

func newTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := sourcev1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestImageBuildReconcileLifecycle(t *testing.T) {
	s := newTestScheme(t)

	gitRepo := &sourcev1.GitRepository{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo-repo",
			Namespace: "flux-system",
		},
		Status: sourcev1.GitRepositoryStatus{
			Artifact: &meta.Artifact{
				URL:      "http://source-controller.flux-system.svc.cluster.local/gitrepository/flux-system/demo-repo/abc.tar.gz",
				Revision: "main@sha1:0123456789abcdef0123456789abcdef01234567",
				Digest:   "sha256:1234",
			},
		},
	}

	authSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "regcred",
			Namespace: "flux-system",
		},
		Data: map[string][]byte{
			corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
		},
	}

	ib := &v1alpha1.ImageBuild{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "demo-app",
			Namespace:  "flux-system",
			Generation: 1,
		},
		Spec: v1alpha1.ImageBuildSpec{
			Interval: metav1.Duration{Duration: 5 * time.Minute},
			SourceRef: v1alpha1.CrossNamespaceSourceReference{
				Kind: sourcev1.GitRepositoryKind,
				Name: "demo-repo",
			},
			Image:                 "ghcr.io/palindrom615/demo-app",
			Tags:                  []string{"{{ .ShortRevision }}", "latest"},
			RegistryAuthSecretRef: &v1alpha1.LocalObjectReference{Name: "regcred"},
			OutputConfigMap: &v1alpha1.OutputConfigMap{
				Name: "demo-tags",
				Key:  "app",
			},
		},
	}

	cl := fake.NewClientBuilder().
		WithScheme(s).
		WithStatusSubresource(&v1alpha1.ImageBuild{}).
		WithObjects(gitRepo, authSecret, ib).
		Build()

	fetcher := &fakeFetcher{}
	bldr := &fakeBuilder{}
	rec := &ImageBuildReconciler{
		Client:  cl,
		Scheme:  s,
		Fetcher: fetcher,
		Builder: bldr,
	}

	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "flux-system", Name: "demo-app"}}

	// 1. Initial build succeeds.
	res, err := rec.Reconcile(context.Background(), req)
	if err != nil {
		t.Fatalf("first reconcile failed: %v", err)
	}
	if res.RequeueAfter != 5*time.Minute {
		t.Fatalf("RequeueAfter = %v, want 5m", res.RequeueAfter)
	}
	if bldr.calls != 1 || fetcher.calls != 1 {
		t.Fatalf("expected 1 build and 1 fetch, got build=%d fetch=%d", bldr.calls, fetcher.calls)
	}
	if len(bldr.lastReq.DockerConfigJSON) == 0 {
		t.Fatal("expected registry auth secret to be loaded")
	}

	var updated v1alpha1.ImageBuild
	if err := cl.Get(context.Background(), req.NamespacedName, &updated); err != nil {
		t.Fatal(err)
	}
	if !apimeta.IsStatusConditionTrue(updated.Status.Conditions, v1alpha1.ReadyCondition) {
		t.Fatalf("expected Ready=True, got conditions: %+v", updated.Status.Conditions)
	}
	if updated.Status.LastBuiltImage != "ghcr.io/palindrom615/demo-app:0123456789ab" {
		t.Fatalf("LastBuiltImage = %q", updated.Status.LastBuiltImage)
	}
	if updated.Status.LastBuiltDigest != "sha256:abcdef123456" {
		t.Fatalf("LastBuiltDigest = %q", updated.Status.LastBuiltDigest)
	}

	var outCM corev1.ConfigMap
	if err := cl.Get(context.Background(), types.NamespacedName{Namespace: "flux-system", Name: "demo-tags"}, &outCM); err != nil {
		t.Fatalf("expected output ConfigMap to be created: %v", err)
	}
	if outCM.Data["app"] != "0123456789ab" {
		t.Fatalf("output ConfigMap data[app] = %q, want 0123456789ab", outCM.Data["app"])
	}

	// 2. Second reconcile with same revision & generation skips rebuild.
	if _, err := rec.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("second reconcile failed: %v", err)
	}
	if bldr.calls != 1 {
		t.Fatalf("expected idempotent skip, got build calls=%d", bldr.calls)
	}

	// 3. Forced reconcile via Flux annotation triggers rebuild.
	updated.Annotations = map[string]string{
		v1alpha1.ReconcileRequestAnnotation: "2027-01-02T01:00:00Z",
	}
	if err := cl.Update(context.Background(), &updated); err != nil {
		t.Fatal(err)
	}
	if _, err := rec.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("forced reconcile failed: %v", err)
	}
	if bldr.calls != 2 {
		t.Fatalf("expected forced rebuild, got build calls=%d", bldr.calls)
	}
}

func TestImageBuildSuspendedSkips(t *testing.T) {
	s := newTestScheme(t)

	ib := &v1alpha1.ImageBuild{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "suspended-app",
			Namespace: "flux-system",
		},
		Spec: v1alpha1.ImageBuildSpec{
			Interval: metav1.Duration{Duration: time.Minute},
			Suspend:  true,
			SourceRef: v1alpha1.CrossNamespaceSourceReference{
				Kind: sourcev1.GitRepositoryKind,
				Name: "missing-repo",
			},
			Image: "ghcr.io/palindrom615/suspended",
		},
	}

	cl := fake.NewClientBuilder().
		WithScheme(s).
		WithStatusSubresource(&v1alpha1.ImageBuild{}).
		WithObjects(ib).
		Build()

	bldr := &fakeBuilder{}
	rec := &ImageBuildReconciler{
		Client:  cl,
		Scheme:  s,
		Fetcher: &fakeFetcher{},
		Builder: bldr,
	}

	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "flux-system", Name: "suspended-app"}}
	if _, err := rec.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("suspended reconcile failed: %v", err)
	}
	if bldr.calls != 0 {
		t.Fatalf("expected 0 builds for suspended resource, got %d", bldr.calls)
	}
}

type blockingBuilder struct {
	started chan struct{}
}

func (b *blockingBuilder) Build(ctx context.Context, _ builder.BuildRequest) (*builder.BuildResult, error) {
	close(b.started)
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestImageBuildCancelInProgressOnNewerRevision(t *testing.T) {
	s := newTestScheme(t)

	gitRepo := &sourcev1.GitRepository{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo-repo",
			Namespace: "flux-system",
		},
		Status: sourcev1.GitRepositoryStatus{
			Artifact: &meta.Artifact{
				URL:      "http://source-controller.flux-system.svc.cluster.local/gitrepository/flux-system/demo-repo/old.tar.gz",
				Revision: "main@sha1:1111111111111111111111111111111111111111",
			},
		},
	}

	ib := &v1alpha1.ImageBuild{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "cancel-demo",
			Namespace:  "flux-system",
			Generation: 1,
		},
		Spec: v1alpha1.ImageBuildSpec{
			Interval: metav1.Duration{Duration: 5 * time.Minute},
			SourceRef: v1alpha1.CrossNamespaceSourceReference{
				Kind: sourcev1.GitRepositoryKind,
				Name: "demo-repo",
			},
			Image: "ghcr.io/palindrom615/cancel-demo",
		},
	}

	cl := fake.NewClientBuilder().
		WithScheme(s).
		WithStatusSubresource(&v1alpha1.ImageBuild{}).
		WithObjects(gitRepo, ib).
		Build()

	bldr := &blockingBuilder{started: make(chan struct{})}
	rec := &ImageBuildReconciler{
		Client:  cl,
		Scheme:  s,
		Fetcher: &fakeFetcher{},
		Builder: bldr,
	}

	key := types.NamespacedName{Namespace: "flux-system", Name: "cancel-demo"}
	type outcome struct {
		res ctrl.Result
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := rec.Reconcile(context.Background(), ctrl.Request{NamespacedName: key})
		done <- outcome{res: res, err: err}
	}()

	<-bldr.started

	// Simulate newer revision arriving from Flux source-controller.
	rec.cancelIfSuperseded(key, "main@sha1:2222222222222222222222222222222222222222")

	out := <-done
	if out.err != nil {
		t.Fatalf("expected nil error on superseded cancel, got: %v", out.err)
	}
	if !out.res.Requeue {
		t.Fatal("expected Requeue=true after canceling superseded build")
	}

	var updated v1alpha1.ImageBuild
	if err := cl.Get(context.Background(), key, &updated); err != nil {
		t.Fatal(err)
	}
	cond := apimeta.FindStatusCondition(updated.Status.Conditions, v1alpha1.ReadyCondition)
	if cond == nil || cond.Reason != v1alpha1.BuildCanceledReason {
		t.Fatalf("expected Ready condition with reason %s, got %+v", v1alpha1.BuildCanceledReason, cond)
	}
}

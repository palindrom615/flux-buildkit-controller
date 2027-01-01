package v1alpha1

import (
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	ImageBuildKind = "ImageBuild"

	// ReconcileRequestAnnotation triggers a forced reconciliation/rebuild when updated,
	// matching FluxCD's standard annotation.
	ReconcileRequestAnnotation = "reconcile.fluxcd.io/requestedAt"

	// Condition types.
	ReadyCondition       = "Ready"
	ReconcilingCondition = "Reconciling"

	// Condition reasons.
	BuildSucceededReason = "BuildSucceeded"
	BuildFailedReason    = "BuildFailed"
	BuildCanceledReason  = "BuildCanceled"
	BuildingReason       = "Building"
	SourceNotReadyReason = "SourceNotReady"
	ArtifactFailedReason = "ArtifactFailed"
	ConfigInvalidReason  = "ConfigInvalid"
)

// LocalObjectReference contains enough information to locate a referenced object
// inside the same namespace.
type LocalObjectReference struct {
	// Name of the referent.
	// +required
	Name string `json:"name"`
}

// CrossNamespaceSourceReference contains enough information to locate a Flux
// source object (GitRepository, OCIRepository, or Bucket).
type CrossNamespaceSourceReference struct {
	// Kind of the Flux source referent.
	// +kubebuilder:validation:Enum=GitRepository;OCIRepository;Bucket
	// +required
	Kind string `json:"kind"`

	// Name of the referent.
	// +required
	Name string `json:"name"`

	// Namespace of the referent. Defaults to the ImageBuild's namespace.
	// +optional
	Namespace string `json:"namespace,omitempty"`
}

// BuildCache configures BuildKit cache import and export entries.
type BuildCache struct {
	// From specifies BuildKit cache import specs (e.g. "type=registry,ref=registry.example.com/app:cache").
	// +optional
	From []string `json:"from,omitempty"`

	// To specifies BuildKit cache export specs (e.g. "type=registry,ref=registry.example.com/app:cache,mode=max").
	// +optional
	To []string `json:"to,omitempty"`
}

// OutputConfigMap configures writing the built image reference, tag, or digest
// into a ConfigMap in the same namespace (useful for Flux HelmRelease valuesFrom).
type OutputConfigMap struct {
	// Name of the ConfigMap to create or update in the ImageBuild's namespace.
	// +required
	Name string `json:"name"`

	// Key in ConfigMap.data to set.
	// +required
	Key string `json:"key"`

	// Field selects which build output to write: "tag" (default), "image", or "digest".
	// +kubebuilder:validation:Enum=tag;image;digest
	// +kubebuilder:default="tag"
	// +optional
	Field string `json:"field,omitempty"`
}

// BuildKitConfig overrides the controller's default buildkitd connection settings.
type BuildKitConfig struct {
	// Address of the buildkitd daemon (e.g. "tcp://buildkitd.buildkit.svc.cluster.local:1234").
	// +optional
	Address string `json:"address,omitempty"`

	// ServerName overrides the TLS SNI hostname when verifying the buildkitd server certificate.
	// +optional
	ServerName string `json:"serverName,omitempty"`

	// TLSSecretRef references a Secret containing ca.crt, tls.crt, and tls.key for mTLS.
	// +optional
	TLSSecretRef *LocalObjectReference `json:"tlsSecretRef,omitempty"`
}

// ImageBuildSpec defines the desired state of an ImageBuild.
type ImageBuildSpec struct {
	// Interval at which to reconcile the ImageBuild.
	// +required
	Interval metav1.Duration `json:"interval"`

	// Timeout for a single BuildKit solve operation. Defaults to 15m.
	// +optional
	Timeout *metav1.Duration `json:"timeout,omitempty"`

	// Suspend tells the controller to suspend reconciliation for this ImageBuild.
	// +optional
	Suspend bool `json:"suspend,omitempty"`

	// CancelInProgress cancels an in-progress build when the referenced Flux source
	// produces a newer revision. Defaults to true.
	// +optional
	CancelInProgress *bool `json:"cancelInProgress,omitempty"`

	// SourceRef references the Flux source artifact containing the build context and Dockerfile.
	// +required
	SourceRef CrossNamespaceSourceReference `json:"sourceRef"`

	// Context is the build context directory relative to the source root. Defaults to ".".
	// +kubebuilder:default="."
	// +optional
	Context string `json:"context,omitempty"`

	// Dockerfile is the path to the Dockerfile relative to Context. Defaults to "Dockerfile".
	// +kubebuilder:default="Dockerfile"
	// +optional
	Dockerfile string `json:"dockerfile,omitempty"`

	// Target sets the target build stage for multi-stage Dockerfiles.
	// +optional
	Target string `json:"target,omitempty"`

	// Platforms lists target platforms to build for (e.g. ["linux/amd64", "linux/arm64"]).
	// +optional
	Platforms []string `json:"platforms,omitempty"`

	// BuildArgs are key-value pairs passed as Dockerfile build arguments.
	// +optional
	BuildArgs map[string]string `json:"buildArgs,omitempty"`

	// Image is the destination image repository without tag (e.g. "ghcr.io/org/app").
	// +required
	Image string `json:"image"`

	// Tags are Go template strings rendered into image tags.
	// Available template fields: Revision, ShortRevision, Branch, Name, Namespace.
	// Defaults to ["{{ .ShortRevision }}"].
	// +optional
	Tags []string `json:"tags,omitempty"`

	// Push controls whether BuildKit pushes the built image to the registry. Defaults to true.
	// +optional
	Push *bool `json:"push,omitempty"`

	// InsecureRegistry allows pushing to a plain HTTP registry.
	// +optional
	InsecureRegistry bool `json:"insecureRegistry,omitempty"`

	// RegistryAuthSecretRef references a kubernetes.io/dockerconfigjson Secret for registry auth.
	// +optional
	RegistryAuthSecretRef *LocalObjectReference `json:"registryAuthSecretRef,omitempty"`

	// Cache configures BuildKit cache import/export.
	// +optional
	Cache *BuildCache `json:"cache,omitempty"`

	// BuildKit overrides the default buildkitd connection settings for this build.
	// +optional
	BuildKit *BuildKitConfig `json:"buildkit,omitempty"`

	// OutputConfigMap optionally writes the built tag, image, or digest into a ConfigMap
	// so downstream Flux HelmReleases can consume it via spec.valuesFrom.
	// +optional
	OutputConfigMap *OutputConfigMap `json:"outputConfigMap,omitempty"`
}

// ImageBuildStatus defines the observed state of an ImageBuild.
type ImageBuildStatus struct {
	// ObservedGeneration is the last observed generation of the ImageBuild object.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Conditions holds the conditions for the ImageBuild.
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// LastHandledReconcileAt holds the value of the most recent reconcile request annotation.
	// +optional
	LastHandledReconcileAt string `json:"lastHandledReconcileAt,omitempty"`

	// LastAttemptedRevision is the revision of the last Flux artifact attempted.
	// +optional
	LastAttemptedRevision string `json:"lastAttemptedRevision,omitempty"`

	// LastBuiltRevision is the revision of the last Flux artifact successfully built.
	// +optional
	LastBuiltRevision string `json:"lastBuiltRevision,omitempty"`

	// LastBuiltImage is the primary image reference produced by the last successful build.
	// +optional
	LastBuiltImage string `json:"lastBuiltImage,omitempty"`

	// LastBuiltDigest is the OCI image digest returned by BuildKit.
	// +optional
	LastBuiltDigest string `json:"lastBuiltDigest,omitempty"`

	// LastBuiltTags lists all tags pushed by the last successful build.
	// +optional
	LastBuiltTags []string `json:"lastBuiltTags,omitempty"`

	// LastBuildDuration records how long the last successful build took.
	// +optional
	LastBuildDuration *metav1.Duration `json:"lastBuildDuration,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=ib;imgbuild
// +kubebuilder:printcolumn:name="Image",type=string,JSONPath=".status.lastBuiltImage"
// +kubebuilder:printcolumn:name="Revision",type=string,JSONPath=".status.lastBuiltRevision"
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Status",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].message`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=".metadata.creationTimestamp"

// ImageBuild is the Schema for the imagebuilds API.
type ImageBuild struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ImageBuildSpec   `json:"spec,omitempty"`
	Status ImageBuildStatus `json:"status,omitempty"`
}

// GetTimeout returns the configured build timeout or the default 15m.
func (in *ImageBuild) GetTimeout() time.Duration {
	if in.Spec.Timeout != nil && in.Spec.Timeout.Duration > 0 {
		return in.Spec.Timeout.Duration
	}
	return 15 * time.Minute
}

// ShouldPush returns true unless spec.push is explicitly false.
func (in *ImageBuild) ShouldPush() bool {
	if in.Spec.Push == nil {
		return true
	}
	return *in.Spec.Push
}

// ShouldCancelInProgress returns true unless spec.cancelInProgress is explicitly false.
func (in *ImageBuild) ShouldCancelInProgress() bool {
	if in.Spec.CancelInProgress == nil {
		return true
	}
	return *in.Spec.CancelInProgress
}

// +kubebuilder:object:root=true

// ImageBuildList contains a list of ImageBuild.
type ImageBuildList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ImageBuild `json:"items"`
}

func init() {
	SchemeBuilder.Register(&ImageBuild{}, &ImageBuildList{})
}

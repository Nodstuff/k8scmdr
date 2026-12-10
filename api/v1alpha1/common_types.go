package v1alpha1

// ChartSource says where a Helm chart's (or a kustomization's) files come from. Exactly one of path,
// git and oci is set.
//
// +kubebuilder:validation:XValidation:rule="[has(self.path), has(self.git), has(self.oci)].filter(x, x).size() == 1",message="set exactly one of path, git and oci"
type ChartSource struct {
	// Path is a local directory, such as a checkout of the app's repo.
	// +optional
	Path string `json:"path,omitempty"`

	// Git is a remote git repository.
	// +optional
	Git *GitSource `json:"git,omitempty"`

	// OCI is a chart in an OCI registry, such as oci://ghcr.io/org/charts/app.
	// +optional
	OCI *OCISource `json:"oci,omitempty"`
}

// GitSource is a git repository at a ref.
type GitSource struct {
	// URL of the repository.
	// +kubebuilder:validation:MinLength=1
	URL string `json:"url"`

	// Ref is a branch, tag or commit.
	// +kubebuilder:default=main
	// +optional
	Ref string `json:"ref,omitempty"`
}

// OCISource is a chart stored in an OCI registry.
type OCISource struct {
	// Ref is the chart reference, starting with oci://.
	// +kubebuilder:validation:Pattern=`^oci://`
	Ref string `json:"ref"`

	// Version of the chart. Empty means the latest.
	// +optional
	Version string `json:"version,omitempty"`
}

// ChartRef points at one chart and says how to layer its values.
type ChartRef struct {
	// Source is where the chart's files come from.
	Source ChartSource `json:"source"`

	// Path is the chart's directory, relative to the source root. Empty means
	// the root. Ignored for OCI sources.
	// +optional
	Path string `json:"path,omitempty"`

	// ValuesFiles are layered in order, relative to the source root.
	// +optional
	ValuesFiles []string `json:"valuesFiles,omitempty"`

	// Enable turns on boolean <name>.enabled toggles that already exist in the
	// chart's values.yaml. It is the only way a Sandbox changes chart values.
	// +optional
	// +listType=set
	Enable []string `json:"enable,omitempty"`
}

// ImageBuild describes one image k8scmdr builds locally and pushes to the
// cluster's registry, and where the chart expects its repository and tag.
type ImageBuild struct {
	// Name identifies the image. With a Project, it must match a Project image.
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Name string `json:"name"`

	// Context is the build context directory, relative to the source root.
	// +kubebuilder:default="."
	// +optional
	Context string `json:"context,omitempty"`

	// Dockerfile path, relative to the context.
	// +kubebuilder:default=Dockerfile
	// +optional
	Dockerfile string `json:"dockerfile,omitempty"`

	// Ko builds a Go main package with ko instead of a Dockerfile: no Docker
	// daemon, and native arm64 on Apple Silicon.
	// +optional
	Ko *KoBuild `json:"ko,omitempty"`

	// Prepare is a command run in the source directory before the build,
	// such as [make, dist] to stage files the Dockerfile copies.
	// +optional
	Prepare []string `json:"prepare,omitempty"`

	// Match is, for a kustomize Project, the image the build replaces: every
	// image: in the rendered workloads whose repository (the reference
	// without its tag or digest) equals Match is set to the pushed image.
	// Empty matches a repository equal to Name or ending in /Name. Helm
	// charts use repositoryKey and tagKey instead.
	// +optional
	Match string `json:"match,omitempty"`

	// RepositoryKey is the dotted chart values path that receives the pushed
	// image's repository, such as image.repository.
	// +optional
	RepositoryKey string `json:"repositoryKey,omitempty"`

	// TagKey is the dotted chart values path that receives the pushed tag,
	// such as image.tag.
	// +optional
	TagKey string `json:"tagKey,omitempty"`
}

// KoBuild is a ko build of one Go main package.
type KoBuild struct {
	// ImportPath is the main package, relative to the context, such as
	// ./cmd/app.
	// +kubebuilder:validation:MinLength=1
	ImportPath string `json:"importPath"`
}

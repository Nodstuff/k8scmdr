package v1alpha1

import (
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Wiring is how the chart is configured for one core mode. Values may use Go
// templates over the tenant's connection details, such as
// {{ .Tenant.Postgres.Secret }}.
type Wiring struct {
	// Enable turns on <name>.enabled toggles.
	// +optional
	// +listType=set
	Enable []string `json:"enable,omitempty"`

	// Values are merged into the chart values for this mode.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:Schemaless
	Values *apiextensionsv1.JSON `json:"values,omitempty"`

	// Secrets are created in the sandbox namespace before the chart is
	// installed, for charts that read credentials from Secrets with fixed
	// names. Keys are Secret names, then data keys. Values are templates like
	// values; {{ random "name" }} gives a value that stays the same for the
	// sandbox's life.
	// +optional
	Secrets map[string]map[string]string `json:"secrets,omitempty"`

	// Drop removes rendered objects before install, for parts of a chart that
	// no value turns off. Prefer values; this is the escape hatch.
	// +optional
	Drop []ObjectSelector `json:"drop,omitempty"`
}

// ObjectSelector picks rendered objects by kind and, optionally, name.
type ObjectSelector struct {
	// +kubebuilder:validation:MinLength=1
	Kind string `json:"kind"`
	// Name of the object. Empty matches every object of the kind.
	// +optional
	Name string `json:"name,omitempty"`
}

// ProjectCore says how the app uses one core service.
type ProjectCore struct {
	// Provider is the k8scmdr core provider, such as postgres. Defaults to the
	// map key.
	// +optional
	Provider string `json:"provider,omitempty"`

	// Options are passed to the provider, such as {extensions: [vector]}.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:Schemaless
	Options *apiextensionsv1.JSON `json:"options,omitempty"`

	// +optional
	Tenant *Wiring `json:"tenant,omitempty"`
	// +optional
	Main *Wiring `json:"main,omitempty"`
	// +optional
	Own *Wiring `json:"own,omitempty"`
}

// Addon is an optional part of the app a sandbox can turn on.
type Addon struct {
	// +optional
	Description string `json:"description,omitempty"`

	// Requires names other add-ons that are turned on with this one.
	// +optional
	// +listType=set
	Requires []string `json:"requires,omitempty"`

	// Images this add-on needs built.
	// +optional
	// +listType=set
	Images []string `json:"images,omitempty"`

	Wiring `json:",inline"`
}

// KustomizeRef points at one kustomization.
//
// +kubebuilder:validation:XValidation:rule="!has(self.source.oci)",message="a kustomization can't come from oci; use path or git"
type KustomizeRef struct {
	// Source is where the app's files come from. A git source checks out the
	// whole repository, because a kustomization may use bases and components
	// outside its own directory.
	Source ChartSource `json:"source"`

	// Path is the kustomization directory (the one with kustomization.yaml),
	// relative to the source root. Empty means the root.
	// +optional
	Path string `json:"path,omitempty"`
}

// ProjectSpec is a saved, shareable recipe for deploying one app. Set exactly
// one of chart and kustomize. A kustomize Project is still installed as a Helm
// release, but it has no Helm values: wiring values and enable, and
// valuesFiles, are not allowed; secrets and drop work as for a chart.
//
// +kubebuilder:validation:XValidation:rule="has(self.chart) != has(self.kustomize)",message="set exactly one of chart and kustomize"
// +kubebuilder:validation:XValidation:rule="!has(self.kustomize) || !has(self.valuesFiles)",message="valuesFiles can't be used with kustomize: kustomize Projects have no Helm values"
type ProjectSpec struct {
	// Chart is the app's Helm chart and its base values.
	// +optional
	Chart *ChartRef `json:"chart,omitempty"`

	// Kustomize is the app's kustomization, instead of a chart.
	// +optional
	Kustomize *KustomizeRef `json:"kustomize,omitempty"`

	// ValuesFiles are layered after chart.valuesFiles, relative to this
	// Project's directory in its catalogue. This is where a sandbox profile
	// lives without touching the app's repo. Helm charts only.
	// +optional
	ValuesFiles []string `json:"valuesFiles,omitempty"`

	// Images the app can build.
	// +optional
	// +listType=map
	// +listMapKey=name
	Images []ImageBuild `json:"images,omitempty"`

	// Always is applied to every sandbox of this project.
	// +optional
	Always *Wiring `json:"always,omitempty"`

	// Core maps each core service the app uses to its wiring.
	// +optional
	Core map[string]ProjectCore `json:"core,omitempty"`

	// Gateway is the Gateway API implementation the app is deployed with.
	// On a cluster with no gateway yet, the first sandbox installs it; a
	// cluster running the other one refuses the sandbox. Empty: whatever the
	// cluster runs, or Portus on a cluster with none.
	// +optional
	Gateway GatewayImplementation `json:"gateway,omitempty"`

	// Addons is the add-on catalogue, by name.
	// +optional
	Addons map[string]Addon `json:"addons,omitempty"`

	// ClusterScoped is the cluster-scoped objects the chart may create, such
	// as a ClusterRole. A sandbox refuses any others. Helm tracks them in the
	// release, so uninstall removes them; the chart must name each one per
	// sandbox (for example with {{ .Release.Namespace }}), or a second
	// sandbox of the Project cannot install. A name may use * and ? to match
	// such per-sandbox names, as in agentkit-*.
	// +optional
	ClusterScoped []ObjectSelector `json:"clusterScoped,omitempty"`
}

// Project is a saved recipe for deploying one app as sandboxes.
//
// +kubebuilder:object:root=true
// +kubebuilder:resource:shortName=proj
type Project struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec ProjectSpec `json:"spec"`
}

// ProjectList is a list of Projects.
//
// +kubebuilder:object:root=true
type ProjectList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Project `json:"items"`
}

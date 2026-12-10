package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// CoreMode says how a sandbox uses one shared core service.
// +kubebuilder:validation:Enum=tenant;main;own
type CoreMode string

const (
	// CoreModeTenant gives the sandbox its own database, account or client on
	// the cluster's shared core service. It is the default.
	CoreModeTenant CoreMode = "tenant"
	// CoreModeMain points the sandbox at main's real data. Migrations are
	// turned off and read-only credentials are used where the service allows.
	CoreModeMain CoreMode = "main"
	// CoreModeOwn runs a private copy of the service in the sandbox namespace.
	CoreModeOwn CoreMode = "own"
)

// DataMode says how a tenant's data starts out.
// +kubebuilder:validation:Enum=seed;clone
type DataMode string

const (
	// DataModeSeed starts empty, then runs the app's migrations and seed jobs.
	DataModeSeed DataMode = "seed"
	// DataModeClone copies a golden dataset into the tenant.
	DataModeClone DataMode = "clone"
)

// CoreBinding is one sandbox's choice for one core service.
//
// +kubebuilder:validation:XValidation:rule="!has(self.data) || self.data != 'clone' || self.mode == 'tenant'",message="data: clone needs mode: tenant"
type CoreBinding struct {
	// Mode is tenant (default), main or own.
	// +kubebuilder:default=tenant
	// +optional
	Mode CoreMode `json:"mode,omitempty"`

	// Data is how a tenant's data starts out: seed (default) or clone.
	// +optional
	Data DataMode `json:"data,omitempty"`
}

// K3sSpec sizes a k3s box on EC2. Instance types must be Graviton (arm64).
type K3sSpec struct {
	// InstanceType is an arm64 Graviton type, such as m8g.large.
	// +kubebuilder:default="m8g.large"
	// +kubebuilder:validation:Pattern=`^[a-z]+[0-9]+g[a-z]*\.[a-z0-9]+$`
	// +optional
	InstanceType string `json:"instanceType,omitempty"`

	// Spot uses a spot instance.
	// +optional
	Spot bool `json:"spot,omitempty"`

	// DiskGiB is the root volume size.
	// +kubebuilder:default=50
	// +kubebuilder:validation:Minimum=20
	// +optional
	DiskGiB int32 `json:"diskGiB,omitempty"`
}

// DedicatedTarget asks k8scmdr to create a cluster just for this sandbox. The
// cluster is named after the sandbox and shares its ttl.
type DedicatedTarget struct {
	// Provider of the dedicated cluster. Only k3s for now.
	// +kubebuilder:validation:Enum=k3s
	Provider string `json:"provider"`

	// K3s sizes the box.
	// +optional
	K3s *K3sSpec `json:"k3s,omitempty"`
}

// SandboxTarget says where the sandbox runs: a namespace on an existing
// Cluster, or a dedicated cluster of its own.
//
// +kubebuilder:validation:XValidation:rule="has(self.cluster) != has(self.dedicated)",message="set exactly one of cluster and dedicated"
type SandboxTarget struct {
	// Cluster is the name of an existing k8scmdr Cluster.
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +kubebuilder:validation:MaxLength=20
	// +optional
	Cluster string `json:"cluster,omitempty"`

	// Dedicated creates a cluster for this sandbox alone.
	// +optional
	Dedicated *DedicatedTarget `json:"dedicated,omitempty"`
}

// SandboxSpec is what a sandbox should look like.
//
// +kubebuilder:validation:XValidation:rule="has(self.project) != has(self.chart)",message="set exactly one of project and chart"
// +kubebuilder:validation:XValidation:rule="!has(self.source) || has(self.project)",message="source overrides a Project's chart source; with chart, set chart.source instead"
type SandboxSpec struct {
	// Project names a saved Project in a catalogue. Use chart instead to
	// point straight at a chart.
	// +optional
	Project string `json:"project,omitempty"`

	// Chart points straight at a Helm chart, without a Project.
	// +optional
	Chart *ChartRef `json:"chart,omitempty"`

	// Source replaces the Project's chart source, such as a local checkout of
	// the branch under test. The Project's chart path and values still apply,
	// and images build from here.
	// +optional
	Source *ChartSource `json:"source,omitempty"`

	// Owner of the sandbox: whoever first deploys it, as the cluster knows
	// them. k8scmdr sets it; a value here is ignored.
	// +optional
	Owner string `json:"owner,omitempty"`

	// TTL after which the reaper deletes the sandbox.
	// +kubebuilder:default="24h"
	// +optional
	TTL *metav1.Duration `json:"ttl,omitempty"`

	// Target is where the sandbox runs.
	Target SandboxTarget `json:"target"`

	// Core binds each core service the app uses to a mode. Keys are core
	// service names, such as postgres or nats.
	// +optional
	Core map[string]CoreBinding `json:"core,omitempty"`

	// Addons are add-ons to turn on, by name. With a Project these come from
	// its catalogue; with a chart they are <name>.enabled toggles.
	// +optional
	// +listType=set
	Addons []string `json:"addons,omitempty"`

	// Build lists images to build locally and push before deploying.
	// +optional
	// +listType=map
	// +listMapKey=name
	Build []ImageBuild `json:"build,omitempty"`
}

// SandboxPhase is where a sandbox is in its life.
// +kubebuilder:validation:Enum=Pending;Provisioning;Deploying;Ready;Failed;Expired
type SandboxPhase string

// SandboxStatus is written by k8scmdr, never by hand.
type SandboxStatus struct {
	// +optional
	Phase SandboxPhase `json:"phase,omitempty"`
	// +optional
	Namespace string `json:"namespace,omitempty"`
	// +optional
	ExpiresAt *metav1.Time `json:"expiresAt,omitempty"`
	// Endpoints maps a service name to its URL.
	// +optional
	Endpoints map[string]string `json:"endpoints,omitempty"`
	// Tenants maps a core service name to the tenant details k8scmdr created,
	// such as {database: sbx_pr_1234}. Never holds secrets.
	// +optional
	Tenants map[string]map[string]string `json:"tenants,omitempty"`
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// Sandbox is one disposable environment for an app.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=sbx
// +kubebuilder:validation:XValidation:rule="self.metadata.name.size() <= 20",message="metadata.name must be at most 20 characters, so generated hostnames stay under the 63-character DNS label limit"
// +kubebuilder:validation:XValidation:rule="self.metadata.name.matches('^[a-z0-9]([-a-z0-9]*[a-z0-9])?$')",message="metadata.name must be a DNS label: lowercase letters, digits and dashes"
type Sandbox struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   SandboxSpec   `json:"spec"`
	Status SandboxStatus `json:"status,omitempty"`
}

// SandboxList is a list of Sandboxes.
//
// +kubebuilder:object:root=true
type SandboxList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Sandbox `json:"items"`
}

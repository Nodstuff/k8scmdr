package v1alpha1

import (
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ClusterProvider says how a Cluster comes to exist. Only eks so far.
// +kubebuilder:validation:Enum=eks
type ClusterProvider string

// ClusterProviderEKS is created by k8scmdr with Terraform.
const ClusterProviderEKS ClusterProvider = "eks"

// AWSSpec is where AWS resources are created.
//
// +kubebuilder:validation:XValidation:rule="!has(self.tags) || self.tags.all(k, !k.startsWith('k8scmdr.dev/'))",message="tag keys starting with k8scmdr.dev/ are set by k8scmdr"
type AWSSpec struct {
	// AccountID is the AWS account the cluster lives in. k8scmdr refuses to
	// run when your credentials point at a different account.
	// +kubebuilder:validation:Pattern=`^[0-9]{12}$`
	AccountID string `json:"accountId"`
	// +kubebuilder:validation:Pattern=`^[a-z]{2}(-[a-z]+)+-[0-9]$`
	Region string `json:"region"`
	// Tags go on every AWS resource k8scmdr creates for the cluster, on top
	// of the defaults in your k8scmdr config. Values may use ${owner} and
	// ${cluster}. k8scmdr adds its own k8scmdr.dev/* tags.
	// +kubebuilder:validation:MaxProperties=40
	// +optional
	Tags map[string]string `json:"tags,omitempty"`
}

// NetworkSpec is the VPC k8scmdr creates for the cluster. It never adopts an
// existing one.
//
// +kubebuilder:validation:XValidation:rule="has(self.create) && self.create",message="create must be true: k8scmdr always creates the cluster's VPC"
type NetworkSpec struct {
	// +optional
	Create bool `json:"create,omitempty"`
	// CIDR of the new VPC.
	// +kubebuilder:default="10.60.0.0/16"
	// +kubebuilder:validation:XValidation:rule="isCIDR(self) && cidr(self).ip().family() == 4",message="must be an IPv4 CIDR, such as 10.60.0.0/16"
	// +optional
	CIDR string `json:"cidr,omitempty"`
}

// NodeGroup is one EKS managed node group. Instance types must be Graviton.
//
// +kubebuilder:validation:XValidation:rule="self.min <= self.max",message="min must not exceed max"
// +kubebuilder:validation:XValidation:rule="!has(self.zones) || self.zones < 2 || (has(self.min) && self.min >= 2)",message="zones: 2 needs min of at least 2, so each zone keeps a node for its volumes"
type NodeGroup struct {
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Name string `json:"name"`
	// InstanceTypes are arm64 Graviton types, such as m8g.xlarge.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:items:Pattern=`^[a-z]+[0-9]+g[a-z]*\.[a-z0-9]+$`
	InstanceTypes []string `json:"instanceTypes"`
	// +kubebuilder:default=1
	// +kubebuilder:validation:Minimum=0
	// +optional
	Min int32 `json:"min,omitempty"`
	// +kubebuilder:default=3
	// +kubebuilder:validation:Minimum=1
	// +optional
	Max int32 `json:"max,omitempty"`
	// +optional
	Spot bool `json:"spot,omitempty"`
	// Zones is how many availability zones the group's nodes spread
	// across: 1 (the default) or 2. Two lets work survive losing a node or
	// a zone, for testing failover. Volumes stay in the zone they were
	// made in, so each zone must keep a node: 2 needs min of at least 2.
	// +kubebuilder:default=1
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=2
	// +optional
	Zones int32 `json:"zones,omitempty"`
	// DiskSize is each node's root volume in GiB (gp3). Absent keeps the
	// AMI's 20 GiB, which CI-style work (images, Nix stores, caches) fills.
	// Changing it replaces the group's nodes one at a time.
	// +kubebuilder:validation:Minimum=20
	// +kubebuilder:validation:Maximum=2000
	// +optional
	DiskSize int32 `json:"diskSize,omitempty"`
}

// EKSSpec describes an EKS cluster k8scmdr creates.
type EKSSpec struct {
	// Version of Kubernetes, such as "1.37".
	// +kubebuilder:validation:Pattern=`^1\.[0-9]+$`
	Version string `json:"version"`
	// +optional
	Network *NetworkSpec `json:"network,omitempty"`
	// +kubebuilder:validation:MinItems=1
	// +listType=map
	// +listMapKey=name
	NodeGroups []NodeGroup `json:"nodeGroups"`
	// PodIdentities give workloads AWS access through EKS Pod Identity: an
	// IAM role per entry, with no keys, that only its one service account
	// can assume.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=20
	// +kubebuilder:validation:XValidation:rule="self.all(a, self.exists_one(b, b.namespace == a.namespace && b.serviceAccount == a.serviceAccount))",message="a service account can have only one pod identity"
	PodIdentities []PodIdentity `json:"podIdentities,omitempty"`
}

// PodIdentity is an IAM role named k8scmdr-<cluster>-<name>, assumed by one
// service account. Anyone who can make that service account in its
// namespace gets the role.
type PodIdentity struct {
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +kubebuilder:validation:MaxLength=32
	Name string `json:"name"`
	// Namespace of the service account; not one of the platform's own.
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:XValidation:rule="!self.startsWith('kube-') && !self.startsWith('k8scmdr-') && !(self in ['cert-manager', 'cnpg-system', 'external-secrets', 'envoy-gateway-system', 'portus-system'])",message="the platform's own namespaces (kube-*, k8scmdr-*, cert-manager, cnpg-system, external-secrets, envoy-gateway-system, portus-system) cannot have a pod identity"
	Namespace string `json:"namespace"`
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`
	// +kubebuilder:validation:MaxLength=253
	ServiceAccount string `json:"serviceAccount"`
	// S3 is the only access a pod identity can have.
	S3 PodIdentityS3 `json:"s3"`
}

// PodIdentityS3 names the buckets a pod identity may use, and nothing else.
//
// +kubebuilder:validation:XValidation:rule="(has(self.read) ? size(self.read) : 0) + (has(self.readWrite) ? size(self.readWrite) : 0) > 0",message="name at least one bucket in read or readWrite"
type PodIdentityS3 struct {
	// Read lists and gets objects.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=20
	// +kubebuilder:validation:items:Pattern=`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`
	// +kubebuilder:validation:XValidation:rule="self.all(b, !b.startsWith('k8scmdr-state-'))",message="k8scmdr's state buckets cannot be given to a pod"
	Read []string `json:"read,omitempty"`
	// ReadWrite also puts and deletes objects.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=20
	// +kubebuilder:validation:items:Pattern=`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`
	// +kubebuilder:validation:XValidation:rule="self.all(b, !b.startsWith('k8scmdr-state-'))",message="k8scmdr's state buckets cannot be given to a pod"
	ReadWrite []string `json:"readWrite,omitempty"`
}

// DNSSpec is the delegated zone sandbox hostnames live under.
type DNSSpec struct {
	// Zone such as sbx.example.com. The cluster's wildcard certificate is
	// *.<cluster>.<zone>.
	// +kubebuilder:validation:Pattern=`^([a-z0-9]([-a-z0-9]*[a-z0-9])?\.)+[a-z]{2,}$`
	Zone string `json:"zone"`
}

// ClusterCore is one shared core service the cluster runs for tenants.
type ClusterCore struct {
	// Provider is the k8scmdr core provider. Defaults to the map key.
	// +optional
	Provider string `json:"provider,omitempty"`
	// Storage for the service's volume.
	// +optional
	Storage *resource.Quantity `json:"storage,omitempty"`
}

// ClusterSpec is what a cluster should look like.
//
// +kubebuilder:validation:XValidation:rule="self.provider == oldSelf.provider",message="provider cannot change after creation"
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.aws) || (has(self.aws) && self.aws.region == oldSelf.aws.region)",message="aws.region cannot change after creation"
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.aws) || (has(self.aws) && self.aws.accountId == oldSelf.aws.accountId)",message="aws.accountId cannot change after creation"
type ClusterSpec struct {
	Provider ClusterProvider `json:"provider"`

	// +optional
	Owner string `json:"owner,omitempty"`

	// Admins may change and delete every sandbox; everyone else only their
	// own. Names are AWS session names before any @domain, as `ls` shows
	// owners. The owner is always an admin.
	// +optional
	// +listType=set
	Admins []string `json:"admins,omitempty"`

	// Access lets more IAM roles use the cluster, such as a CI role. Anyone
	// using the creator's role already can.
	// +optional
	Access *AccessSpec `json:"access,omitempty"`

	// +kubebuilder:validation:Required
	AWS *AWSSpec `json:"aws,omitempty"`
	// +kubebuilder:validation:Required
	EKS *EKSSpec `json:"eks,omitempty"`

	DNS DNSSpec `json:"dns"`

	// Gateway pins the gateway's versions, and can install one up front.
	// Default: none until the first sandbox, which picks it.
	// +optional
	Gateway *GatewaySpec `json:"gateway,omitempty"`

	// Registry configures the cluster's image registry.
	// +optional
	Registry *RegistrySpec `json:"registry,omitempty"`

	// Core lists the shared core services sandboxes take tenants on. Empty:
	// none, and sandboxes bring their own.
	// +optional
	Core map[string]ClusterCore `json:"core,omitempty"`

	// CoreClients are namespaces outside sandboxes whose apps may reach the
	// core's Postgres and NATS, such as an app using a tenant from `k8scmdr
	// tenant create`. It opens the network only: it grants no Kubernetes
	// permissions. Sandboxes' namespaces and spec.access.namespaced's need
	// no entry.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=50
	// +kubebuilder:validation:XValidation:rule="self.all(n, !n.startsWith('kube-') && !n.startsWith('k8scmdr-') && !(n in ['cert-manager', 'cnpg-system', 'external-secrets', 'envoy-gateway-system', 'portus-system']))",message="the platform's own namespaces (kube-*, k8scmdr-*, cert-manager, cnpg-system, external-secrets, envoy-gateway-system, portus-system) cannot be core clients"
	// +kubebuilder:validation:items:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +kubebuilder:validation:items:MaxLength=63
	CoreClients []string `json:"coreClients,omitempty"`

	// Operators installs opt-in operators for projects that bring their own
	// custom resources: CloudNativePG, external-secrets. Default: none.
	// +optional
	Operators *OperatorsSpec `json:"operators,omitempty"`

	// VPN runs a WireGuard server in the cluster, so laptops reach sandboxes
	// by their real names (`k8scmdr vpn join`). Set it, even to {}, to turn
	// it on.
	// +optional
	VPN *VPNSpec `json:"vpn,omitempty"`
}

// RegistrySpec configures the cluster's image registry.
type RegistrySpec struct {
	// PushAuth makes the registry ask for a login to push or delete images;
	// pulling stays anonymous. Set it, even to {}, to turn it on. Without
	// it, anyone in the cluster or on its VPN can replace an image.
	// +optional
	PushAuth *RegistryPushAuth `json:"pushAuth,omitempty"`
}

// RegistryPushAuth says who besides k8scmdr gets the registry's push login.
type RegistryPushAuth struct {
	// Clients are namespaces that push, and get a copy of the login.
	// +optional
	// +listType=map
	// +listMapKey=namespace
	Clients []RegistryClient `json:"clients,omitempty"`
}

// RegistryClient is a namespace that gets a copy of the push login, in a
// Secret with keys username and password.
type RegistryClient struct {
	// +kubebuilder:validation:MinLength=1
	Namespace string `json:"namespace"`
	// SecretName is the copy's name.
	// +kubebuilder:default=k8scmdr-registry-push
	// +optional
	SecretName string `json:"secretName,omitempty"`
}

// OperatorsSpec lists the operators a cluster runs. Each is off until its
// field is set, even to {}.
type OperatorsSpec struct {
	// CloudNativePG runs the CloudNativePG operator in cnpg-system, so a
	// project can have its own Postgres clusters (replicas, failover).
	// +optional
	CloudNativePG *OperatorSpec `json:"cloudnativePG,omitempty"`

	// ExternalSecrets runs external-secrets in external-secrets, with a
	// ClusterSecretStore named aws-secrets-manager and one named
	// aws-parameter-store. Their AWS access is limited to secrets named
	// k8scmdr/<cluster>/* and parameters named /k8scmdr/<cluster>/*, and
	// only the namespaces in namespaces may use them: each of those can
	// read all of it.
	// +optional
	ExternalSecrets *ExternalSecretsSpec `json:"externalSecrets,omitempty"`
}

// ExternalSecretsSpec configures external-secrets.
type ExternalSecretsSpec struct {
	OperatorSpec `json:",inline"`

	// Namespaces may use the two ClusterSecretStores; no other namespace
	// can. Empty: none can.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=50
	// +kubebuilder:validation:items:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +kubebuilder:validation:items:MaxLength=63
	Namespaces []string `json:"namespaces,omitempty"`
}

// OperatorSpec configures one operator.
type OperatorSpec struct {
	// Version of the operator's Helm chart. Empty: the version this k8scmdr
	// pins.
	// +kubebuilder:validation:Pattern=`^v?[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`
	// +optional
	Version string `json:"version,omitempty"`
}

// VPNSpec configures the cluster's WireGuard server. It listens on one UDP
// port behind an internet-facing NLB; WireGuard answers nothing that is not
// signed by a known peer.
type VPNSpec struct {
	// Port is the UDP port on the load balancer.
	// +kubebuilder:default=51820
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	// +optional
	Port int32 `json:"port,omitempty"`

	// ClientCIDR is where peer addresses come from. The server takes the
	// first address. It must not overlap the VPC or the service network.
	// +kubebuilder:default="10.99.0.0/24"
	// +kubebuilder:validation:XValidation:rule="isCIDR(self) && cidr(self).ip().family() == 4 && cidr(self).prefixLength() <= 29",message="must be an IPv4 CIDR of /29 or larger, such as 10.99.0.0/24"
	// +optional
	ClientCIDR string `json:"clientCIDR,omitempty"`

	// SourceRanges limits who can reach the port, such as the office's
	// egress addresses. Empty means anywhere.
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=43
	// +kubebuilder:validation:XValidation:rule="self.all(r, isCIDR(r))",message="each entry must be a CIDR, such as 203.0.113.0/24"
	// +optional
	// +listType=set
	SourceRanges []string `json:"sourceRanges,omitempty"`
}

// ClusterPhase is where a cluster is in its life.
// +kubebuilder:validation:Enum=Provisioning;Bootstrapping;Ready;Degraded;Destroying
type ClusterPhase string

// ClusterStatus is written by k8scmdr, never by hand.
type ClusterStatus struct {
	// +optional
	Phase ClusterPhase `json:"phase,omitempty"`
	// APIServer is the cluster's API endpoint.
	// +optional
	APIServer string `json:"apiServer,omitempty"`

	// CertificateAuthority is the API's CA bundle, base64 PEM, so any
	// machine with the state bucket can write a kubeconfig (it holds no
	// credential: tokens come from `aws eks get-token`).
	// +optional
	CertificateAuthority string `json:"certificateAuthority,omitempty"`
	// +optional
	Registry string `json:"registry,omitempty"`
	// HostedZoneID is the public Route53 zone found for spec.dns.zone. While
	// it is empty the cluster has no wildcard certificate.
	// +optional
	HostedZoneID string `json:"hostedZoneID,omitempty"`
	// PublicRecords are the DNS names k8scmdr created in HostedZoneID for
	// spec.gateway.public, so it removes only its own.
	// +optional
	PublicRecords []string `json:"publicRecords,omitempty"`
	// State is where the Terraform state and this record live.
	// +optional
	State string `json:"state,omitempty"`
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// Cluster is somewhere sandboxes run.
//
// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:subresource:status
// +kubebuilder:validation:XValidation:rule="self.metadata.name.size() <= 20",message="metadata.name must be at most 20 characters"
// +kubebuilder:validation:XValidation:rule="self.metadata.name.matches('^[a-z0-9]([-a-z0-9]*[a-z0-9])?$')",message="metadata.name must be a DNS label: lowercase letters, digits and dashes"
type Cluster struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ClusterSpec   `json:"spec"`
	Status ClusterStatus `json:"status,omitempty"`
}

// ClusterList is a list of Clusters.
//
// +kubebuilder:object:root=true
type ClusterList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Cluster `json:"items"`
}

// GatewayImplementation is a Gateway API controller k8scmdr can install.
// +kubebuilder:validation:Enum=envoy;portus
type GatewayImplementation string

const (
	// GatewayEnvoy is Envoy Gateway (gateway.envoyproxy.io).
	GatewayEnvoy GatewayImplementation = "envoy"
	// GatewayPortus is Portus (github.com/Portus-Gateway/Portus).
	GatewayPortus GatewayImplementation = "portus"
)

// GatewaySpec is the cluster's gateway. A cluster runs at most one
// implementation, and starts with none: the first sandbox deployed installs
// the one its Project names, else Portus. Every sandbox's HTTPRoutes attach
// to its Gateway "sandboxes" in k8scmdr-system.
//
// +kubebuilder:validation:XValidation:rule="(has(self.implementation) && self.implementation == 'portus') || !(has(self.clientCertificates) || has(self.backendClientCertificate) || has(self.public) || (has(self.portus) && (has(self.portus.aiGateway) || has(self.portus.idp))))",message="clientCertificates, backendClientCertificate, public, portus.aiGateway and portus.idp need implementation: portus"
type GatewaySpec struct {
	// Implementation, if set, is installed by `cluster up` before any
	// sandbox. A cluster already running another one refuses it.
	// +optional
	Implementation GatewayImplementation `json:"implementation,omitempty"`

	// Portus configures the Portus gateway, when the cluster gets it: its
	// chart version and AI gateway.
	// +optional
	Portus *PortusSpec `json:"portus,omitempty"`
	// Envoy pins Envoy Gateway's chart version, when the cluster gets it.
	// Empty: the version this k8scmdr pins.
	// +optional
	Envoy *GatewayChart `json:"envoy,omitempty"`

	// ClientCertificates makes the HTTPS listener ask clients for a
	// certificate, for apps that log in with one. Off when absent.
	// +optional
	ClientCertificates *ClientCertificates `json:"clientCertificates,omitempty"`

	// BackendClientCertificate makes the Gateways present a client
	// certificate to every backend they reach over TLS, so a backend can
	// refuse callers that are not the gateway. Backends that ask for none
	// ignore it. Needs implementation: portus. Off when absent.
	// +optional
	BackendClientCertificate *BackendClientCertificate `json:"backendClientCertificate,omitempty"`

	// Public serves chosen hostnames to the internet, without the VPN. They
	// get a second Gateway, "public" in k8scmdr-system, behind its own
	// internet-facing load balancer, and public DNS records. Only HTTPRoutes
	// that attach to that Gateway are reachable from outside; everything on
	// "sandboxes" stays private. Needs implementation: portus, and TLS. Off when absent.
	// +optional
	Public *PublicGateway `json:"public,omitempty"`

	// API is the Gateway API CRD release k8scmdr installs before the
	// controller. Empty: for Portus, the release this k8scmdr pins; for
	// Envoy, the CRDs its chart bundles.
	// +optional
	API *GatewayAPISpec `json:"api,omitempty"`
}

// PublicGateway lists what the internet may reach.
type PublicGateway struct {
	// Hostnames are the names served publicly, each with the namespaces
	// whose HTTPRoutes may claim it. A route there decides which paths are
	// public; the app behind it decides who may use them.
	// +kubebuilder:validation:MinItems=1
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:XValidation:rule="self.all(a, self.exists_one(b, b.name == a.name))",message="each public hostname needs its own name"
	Hostnames []PublicHostname `json:"hostnames"`

	// SourceRanges, if set, are the only client CIDRs the load balancer
	// accepts. Empty: anyone.
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=43
	// +kubebuilder:validation:XValidation:rule="self.all(r, isCIDR(r))",message="each entry must be a CIDR, such as 203.0.113.0/24"
	// +optional
	SourceRanges []string `json:"sourceRanges,omitempty"`
}

// PublicHostname is one public name under <cluster>.<zone>.
type PublicHostname struct {
	// Name is the first label: "shop" serves shop.<cluster>.<zone>.
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +kubebuilder:validation:MaxLength=63
	Name string `json:"name"`

	// Namespaces may attach routes for this name to the public Gateway.
	// No other namespace can.
	// +kubebuilder:validation:MinItems=1
	Namespaces []string `json:"namespaces"`

	// TLS is where the client's TLS ends. Terminate: at the gateway, with
	// the cluster's wildcard certificate, and HTTPRoutes attach.
	// Passthrough: at the backend, which presents its own certificate and
	// can ask for the client's; the gateway routes by SNI alone and never
	// decrypts, and only TLSRoutes attach.
	// +kubebuilder:validation:Enum=Terminate;Passthrough
	// +kubebuilder:default=Terminate
	// +optional
	TLS PublicTLSMode `json:"tls,omitempty"`
}

// PublicTLSMode is where a public hostname's TLS ends.
type PublicTLSMode string

// The places a public hostname's TLS can end.
const (
	PublicTLSTerminate   PublicTLSMode = "Terminate"
	PublicTLSPassthrough PublicTLSMode = "Passthrough"
)

// ClientCertificates is the HTTPS listener's check of client certificates.
// It applies to every hostname on port 443, and is optional: a client
// without a valid certificate still connects, so the app behind the route
// decides what a certificate is needed for. Needs implementation: portus, and TLS.
type ClientCertificates struct {
	// TrustBundles are the ClusterTrustBundles whose CAs the gateway
	// trusts. k8scmdr copies them to the ConfigMap k8scmdr-client-ca in
	// k8scmdr-system, and its reaper keeps the copy current, so a rotated
	// CA reaches the gateway within a minute. Each must exist before
	// `cluster up`.
	// +kubebuilder:validation:MinItems=1
	TrustBundles []string `json:"trustBundles"`
}

// BackendClientCertificate is the certificate the Gateways present to
// backends. Set it, even to {}, to turn it on. cert-manager issues it from a
// CA of the cluster's own and renews it daily; its only name is the URI
// spiffe://<cluster>/k8scmdr-system/gateway. `cluster up` publishes the CA in
// the ClusterTrustBundle k8scmdr-gateway-client-ca, for backends to trust.
type BackendClientCertificate struct{}

// PortusSpec configures the Portus gateway.
type PortusSpec struct {
	// Version of the chart, such as 0.6.1. Empty: the version this
	// k8scmdr pins.
	// +optional
	// +kubebuilder:validation:Pattern=`^v?[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`
	Version string `json:"version,omitempty"`

	// AIGateway turns on Portus's AI gateway: the ledger, which meters
	// model and MCP traffic, and the data planes that serve AIRoute,
	// AIProvider and AIUsagePolicy objects. Off when absent.
	// +optional
	AIGateway *PortusAIGateway `json:"aiGateway,omitempty"`

	// IDP turns on Portus's OIDC provider (portus-idp), which serves the
	// IdentityProvider and OIDCClient objects. Needs Portus 0.7.0 or
	// later. Off when absent.
	// +optional
	IDP *PortusIDP `json:"idp,omitempty"`
}

// PortusIDP is Portus's OIDC provider. Set it, even to {}, to turn it on.
type PortusIDP struct{}

// PortusAIGateway is Portus's AI gateway. Set it, even to {}, to turn it on.
type PortusAIGateway struct {
	// Webhook receives the ledger's budget and refusal events. One per
	// cluster. Off when absent.
	// +optional
	Webhook *PortusWebhook `json:"webhook,omitempty"`

	// JWTIssuers are the OAuth issuers whose bearer tokens AIRoutes may
	// accept (an AIRoute's spec.auth.jwt.issuer must be one of them).
	// +optional
	JWTIssuers []string `json:"jwtIssuers,omitempty"`

	// LedgerClients are the namespaces whose pods may reach the ledger's
	// HTTP API: usage reads and API key administration. A NetworkPolicy
	// admits only these, Portus's own pods and the data planes, and
	// k8scmdr copies the ledger's admin token (portus-gateway-ledger-admin,
	// key token) and the webhook's Secret into each of them.
	// +optional
	LedgerClients []string `json:"ledgerClients,omitempty"`
}

// PortusWebhook is where the ledger POSTs its events, each signed with an
// HMAC key from a Secret in portus-system.
type PortusWebhook struct {
	// URL receives the events, such as an in-cluster Service's.
	// +kubebuilder:validation:Pattern=`^https?://`
	URL string `json:"url"`

	// SecretName is a Secret in portus-system that holds the HMAC key, for
	// a key you manage: create it before `cluster up`, as the ledger does
	// not start without it. Empty: k8scmdr generates one,
	// k8scmdr-ledger-webhook (key secret), and copies it to the
	// ledgerClients namespaces.
	// +optional
	SecretName string `json:"secretName,omitempty"`

	// SecretKey is the key in SecretName's Secret. Default: secret.
	// +optional
	SecretKey string `json:"secretKey,omitempty"`
}

// GatewayChart pins an implementation's Helm chart.
type GatewayChart struct {
	// Version of the chart, such as 0.5.0.
	// +kubebuilder:validation:Pattern=`^v?[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`
	Version string `json:"version"`
}

// GatewayAPISpec is a release of the Gateway API CRDs.
type GatewayAPISpec struct {
	// Version is a gateway-api release tag, such as v1.7.0.
	// +kubebuilder:validation:Pattern=`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`
	// +optional
	Version string `json:"version,omitempty"`

	// Channel is standard or experimental. Default: experimental.
	// +kubebuilder:validation:Enum=standard;experimental
	// +optional
	Channel string `json:"channel,omitempty"`
}

// AccessSpec lists who besides the cluster's creator reaches its API.
type AccessSpec struct {
	// Roles are IAM role ARNs, given cluster-admin in Kubernetes. Who may
	// change which sandbox is still decided by owner and admins.
	// +optional
	// +listType=set
	Roles []string `json:"roles,omitempty"`

	// Namespaced are identities that may change only their own namespaces,
	// for a tenant that deploys with kubectl or Helm rather than as a
	// sandbox. `k8scmdr cluster kubeconfig CLUSTER --as NAME` writes a
	// kubeconfig that acts as one. It holds the same AWS credentials, so it
	// prevents mistakes, not intent: the platform's releases and every
	// other namespace are out of its reach.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=50
	// +kubebuilder:validation:XValidation:rule="self.all(a, self.exists_one(b, b.name == a.name))",message="each namespaced identity needs its own name"
	Namespaced []NamespacedAccess `json:"namespaced,omitempty"`
}

// NamespacedAccess is one identity limited to some namespaces.
type NamespacedAccess struct {
	// Name of the identity; Kubernetes sees the user k8scmdr:access:<name>.
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +kubebuilder:validation:MaxLength=40
	Name string `json:"name"`

	// Namespaces it may change: admin within each, plus the routes, Portus
	// and CloudNativePG kinds the platform installs. k8scmdr creates any
	// that do not exist, and never deletes them.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=50
	// +kubebuilder:validation:XValidation:rule="self.all(n, !n.startsWith('kube-') && !n.startsWith('k8scmdr-') && !(n in ['cert-manager', 'cnpg-system', 'external-secrets', 'envoy-gateway-system', 'portus-system']))",message="the platform's own namespaces (kube-*, k8scmdr-*, cert-manager, cnpg-system, external-secrets, envoy-gateway-system, portus-system) cannot be given to a namespaced identity"
	// +kubebuilder:validation:items:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +kubebuilder:validation:items:MaxLength=63
	// +listType=set
	Namespaces []string `json:"namespaces"`
}

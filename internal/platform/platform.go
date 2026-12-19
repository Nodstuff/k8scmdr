// Package platform installs the fixed layer every k8scmdr cluster runs:
// cert-manager, Envoy Gateway, the Zot registry and k8scmdr's own objects
// (the sandboxes Gateway and, once DNS is delegated, the wildcard
// certificate). Every component is a pinned Helm chart, upgraded or installed
// in order, so running it again converges.
package platform

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/vpn"
)

//go:embed chart chart/templates/*.yaml
var chartFS embed.FS

// Namespace holds k8scmdr's own objects and the registry.
const Namespace = "k8scmdr-system"

const (
	// ReaperConfigMap, in Namespace, holds the Cluster record the reaper
	// reads to reach the core; ReaperClusterKey is its key.
	ReaperConfigMap  = "k8scmdr-reaper-cluster"
	ReaperClusterKey = "cluster.yaml"
)

// Gateway is the shared Gateway in Namespace that sandbox HTTPRoutes attach to.
const Gateway = "sandboxes"

// RegistryNodePort is where each node's containerd finds Zot; the eks
// module's hosts.toml points registry.<cluster>.<zone> at localhost on it.
const RegistryNodePort = 30500

// Options describe the cluster being bootstrapped.
type Options struct {
	Cluster string
	Zone    string
	// RegistryStorage is the size of Zot's volume, such as "50Gi".
	RegistryStorage string
	// RegistryPushAuth makes Zot ask for a login to push or delete. The
	// RegistrySecret must exist first.
	RegistryPushAuth bool
	// TLS, if set, issues the wildcard certificate with DNS-01 on Route53.
	TLS *TLSOptions
	// VPN, if set, runs the WireGuard server. Its Secret must exist first;
	// see vpn.Server.Ensure.
	VPN *VPNOptions
	// Gateway is the Gateway API implementation, if the cluster has one
	// yet; see GatewayFor.
	Gateway GatewayOptions
	// Admins may change every sandbox; see sandbox.Admins.
	Admins []string
	// Operators are the opt-in operators to install; see OperatorsFor.
	Operators OperatorsOptions
}

// VPNOptions configure the WireGuard server.
type VPNOptions struct {
	Port int32
	// Address is the server's tunnel address with the client prefix, such
	// as 10.99.0.1/24; CIDR is the client network.
	Address, CIDR string
	SourceRanges  []string
	// Tags go on the load balancer.
	Tags map[string]string
	// InterfaceVersion is vpn.Server.InterfaceVersion.
	InterfaceVersion string
}

// TLSOptions configure the Let's Encrypt wildcard certificate.
type TLSOptions struct {
	Email        string
	HostedZoneID string
	Region       string
	// Role is the IAM role the eks module makes for DNS-01.
	Role    string
	Staging bool
}

// Component is one Helm release.
type Component struct {
	Release   string
	Namespace string
	// Chart is an oci:// reference, a chart name in RepoURL, or empty for
	// an embedded chart: Files, or else the k8scmdr-platform chart.
	Chart   string
	RepoURL string
	Version string
	// Files is an embedded chart, with Chart.yaml at its root.
	Files  fs.FS
	Values map[string]any
	// OwnedOnly refuses to upgrade a release of the same name that k8scmdr
	// did not install, rather than take it over: an operator someone
	// installed by hand, whose objects k8scmdr would otherwise come to own
	// and, on removal, delete.
	OwnedOnly bool
}

// Components lists the releases in install order: CRDs before the objects
// that use them. The operators come right after cert-manager, so their CRDs
// exist before the k8scmdr-platform chart renders objects of their kinds (the
// external-secrets stores).
func Components(o Options) []Component {
	storage := o.RegistryStorage
	if storage == "" {
		storage = "50Gi"
	}
	zot := map[string]any{
		"service":     map[string]any{"type": "NodePort", "nodePort": RegistryNodePort},
		"persistence": true,
		"pvc":         map[string]any{"storage": storage},
		"mountConfig": true,
		"configFiles": map[string]any{"config.json": zotConfig},
	}
	if o.RegistryPushAuth {
		zot["configFiles"] = map[string]any{"config.json": zotPushAuthConfig}
		zot["externalSecrets"] = []any{map[string]any{"secretName": RegistrySecret, "mountPath": "/etc/zot-login"}}
	}
	own := map[string]any{
		"cluster":   o.Cluster,
		"zone":      o.Zone,
		"gateway":   o.Gateway.values(),
		"ownership": map[string]any{"admins": o.Admins},
		"operators": o.Operators.values(),
	}
	if o.TLS != nil {
		own["tls"] = map[string]any{
			"enabled":      true,
			"email":        o.TLS.Email,
			"hostedZoneID": o.TLS.HostedZoneID,
			"region":       o.TLS.Region,
			"role":         o.TLS.Role,
			"staging":      o.TLS.Staging,
		}
	}
	if v := o.VPN; v != nil {
		own["vpn"] = map[string]any{
			"enabled": true, "port": v.Port, "address": v.Address, "cidr": v.CIDR,
			"sourceRanges": v.SourceRanges, "tags": tagString(v.Tags),
			"interfaceVersion": v.InterfaceVersion,
		}
	}
	var gateway []Component
	if o.Gateway.Implementation != "" {
		gateway = append(gateway, o.Gateway.component())
	}
	return slices.Concat([]Component{
		{
			Release:   "cert-manager",
			Namespace: "cert-manager",
			Chart:     "oci://quay.io/jetstack/charts/cert-manager",
			Version:   "v1.21.3",
			Values: map[string]any{
				"crds": map[string]any{"enabled": true},
			},
		},
	}, o.Operators.components(), gateway, []Component{
		{
			Release:   "zot",
			Namespace: Namespace,
			Chart:     "zot",
			RepoURL:   "https://zotregistry.dev/helm-charts",
			Version:   "0.2.0",
			Values:    zot,
		},
		{
			Release:   "k8scmdr-platform",
			Namespace: Namespace,
			Values:    own,
		},
	})
}

// tagString is tags as the AWS load balancer annotation wants them: k=v,k=v.
func tagString(tags map[string]string) string {
	var kv []string
	for _, k := range slices.Sorted(maps.Keys(tags)) {
		kv = append(kv, k+"="+tags[k])
	}
	return strings.Join(kv, ",")
}

// zotConfig keeps images on the volume and collects garbage. It has no auth:
// anyone in the cluster or on its VPN can push, unless
// spec.registry.pushAuth swaps in zotPushAuthConfig. Zot's server stops reading a request, and writing a response,
// after 60s unless told otherwise: a layer of a few hundred MB pushed over
// the VPN, or pulled by a busy node, takes longer, and the upload is lost.
const zotConfig = `{
  "storage": { "rootDirectory": "/var/lib/registry", "gc": true, "dedupe": true },
  "http": { "address": "0.0.0.0", "port": "5000", "readTimeout": "1h", "writeTimeout": "1h" },
  "log": { "level": "info" }
}`

// zotPushAuthConfig is zotConfig with a login to push or delete. Reading
// stays anonymous: the nodes pull without one.
const zotPushAuthConfig = `{
  "storage": { "rootDirectory": "/var/lib/registry", "gc": true, "dedupe": true },
  "http": { "address": "0.0.0.0", "port": "5000", "readTimeout": "1h", "writeTimeout": "1h",
    "auth": { "htpasswd": { "path": "/etc/zot-login/htpasswd" } },
    "accessControl": { "repositories": { "**": {
      "anonymousPolicy": ["read"],
      "policies": [{ "users": ["` + registryUser + `"], "actions": ["read", "create", "update", "delete"] }]
    } } }
  },
  "log": { "level": "info" }
}`

// Installer applies Components to one cluster.
type Installer struct {
	// Kubeconfig is the path of the cluster's kubeconfig.
	Kubeconfig string
	// CacheDir holds downloaded charts and repository indexes.
	CacheDir string
	Timeout  time.Duration
	Log      io.Writer
}

// Install upgrades or installs every component in order.
func (in *Installer) Install(ctx context.Context, o Options) error {
	return in.Apply(ctx, Components(o)...)
}

// Apply upgrades or installs each component in order, waiting for each to
// be ready before the next.
func (in *Installer) Apply(ctx context.Context, cs ...Component) error {
	for _, c := range cs {
		start := time.Now()
		fmt.Fprintf(in.log(), "platform: %s %s…\n", c.Release, c.Version)
		if err := in.apply(ctx, c); err != nil {
			return fmt.Errorf("%s: %w", c.Release, err)
		}
		fmt.Fprintf(in.log(), "platform: %s ready (%s)\n", c.Release, time.Since(start).Round(time.Second))
	}
	return nil
}

func (in *Installer) log() io.Writer {
	if in.Log == nil {
		return io.Discard
	}
	return in.Log
}

// PlatformChart is the embedded k8scmdr-platform chart.
func PlatformChart() fs.FS {
	sub, err := fs.Sub(chartFS, "chart")
	if err != nil {
		panic(err)
	}
	return sub
}

// extractChart writes the chart in fsys to dir.
func extractChart(fsys fs.FS, dir string) error {
	return fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		dst := filepath.Join(dir, path)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		data, err := fs.ReadFile(fsys, path)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, data, 0o644)
	})
}

// ForClusters adapts the Installer to cluster.Platform: one Installer per
// cluster, built from its record.
type ForClusters struct {
	CacheDir    string
	Log         io.Writer
	ACMEEmail   string
	ACMEStaging bool
	// Records keeps spec.gateway.public's DNS records; needed only by a
	// cluster that has or had public names.
	Records Records
}

// Installer is the Helm installer for the cluster behind kubeconfig.
func (f ForClusters) Installer(kubeconfig string) *Installer {
	return &Installer{Kubeconfig: kubeconfig, CacheDir: filepath.Join(f.CacheDir, "helm"), Log: f.Log}
}

// Install installs the platform on c: the gateway only if the cluster
// already runs one or c's spec names one.
func (f ForClusters) Install(ctx context.Context, c *v1alpha1.Cluster, kubeconfig string) error {
	k, err := kubeClient(kubeconfig)
	if err != nil {
		return err
	}
	impl, err := InstalledGateway(ctx, k)
	if err != nil {
		return err
	}
	if g := c.Spec.Gateway; g != nil && g.Implementation != "" {
		if impl, _, err = pickGateway(impl, g.Implementation); err != nil {
			return fmt.Errorf("spec.gateway.implementation: %w", err)
		}
	}
	return f.install(ctx, c, kubeconfig, k, impl, false)
}

// EnsureGateway makes sure c runs a gateway that suits want ("" for any),
// installing one if it has none yet. It returns the implementation and
// whether it was installed just now.
func (f ForClusters) EnsureGateway(ctx context.Context, c *v1alpha1.Cluster, kubeconfig string, want v1alpha1.GatewayImplementation) (v1alpha1.GatewayImplementation, bool, error) {
	k, err := kubeClient(kubeconfig)
	if err != nil {
		return "", false, err
	}
	installed, err := InstalledGateway(ctx, k)
	if err != nil {
		return "", false, err
	}
	impl, install, err := pickGateway(installed, want)
	if err != nil || !install {
		return impl, false, err
	}
	return impl, true, f.install(ctx, c, kubeconfig, k, impl, true)
}

// install applies the platform with gateway impl ("" for none). With
// gatewayOnly it applies just what the gateway changes: the Gateway API
// CRDs, the implementation and the k8scmdr-platform chart.
func (f ForClusters) install(ctx context.Context, c *v1alpha1.Cluster, kubeconfig string, k kubernetes.Interface, impl v1alpha1.GatewayImplementation, gatewayOnly bool) error {
	if err := portusOnly(c.Spec.Gateway); err != nil {
		return err
	}
	o := Options{Cluster: c.Name, Zone: c.Spec.DNS.Zone, Admins: admins(c), Operators: OperatorsFor(c)}
	if impl != "" {
		o.Gateway = GatewayFor(c, impl)
		if err := o.Gateway.validate(); err != nil {
			return err
		}
		if c.Spec.AWS != nil {
			o.Gateway.Tags = tagString(c.Spec.AWS.Tags)
		}
		if v := o.Gateway.APIVersion; v != "" {
			if err := f.applyGatewayAPI(ctx, kubeconfig, v, o.Gateway.APIChannel); err != nil {
				return fmt.Errorf("the Gateway API %s %s CRDs: %w", v, o.Gateway.APIChannel, err)
			}
		}
	}
	if c.Status.HostedZoneID != "" {
		o.TLS = &TLSOptions{
			Email:        f.ACMEEmail,
			HostedZoneID: c.Status.HostedZoneID,
			Region:       c.Spec.AWS.Region,
			Role:         fmt.Sprintf("arn:aws:iam::%s:role/k8scmdr-%s-acme", c.Spec.AWS.AccountID, c.Name),
			Staging:      f.ACMEStaging,
		}
	}
	if v := c.Spec.VPN; v != nil {
		vo, err := ensureVPN(ctx, k, v, impl)
		if err != nil {
			return fmt.Errorf("vpn: %w", err)
		}
		if c.Spec.AWS != nil {
			vo.Tags = c.Spec.AWS.Tags
		}
		o.VPN = vo
	}
	if r := c.Spec.Registry; r != nil && r.PushAuth != nil {
		if err := ensureRegistryLogin(ctx, k); err != nil {
			return fmt.Errorf("the registry's login: %w", err)
		}
		o.RegistryPushAuth = true
	}
	cs := Components(o)
	if gatewayOnly {
		cs = slices.DeleteFunc(cs, func(c Component) bool {
			return c.Release != o.Gateway.component().Release && c.Release != "k8scmdr-platform"
		})
	}
	if o.Gateway.ClientCA && o.TLS == nil {
		return errors.New("spec.gateway.clientCertificates needs HTTPS, and the cluster has no certificate: give it spec.dns")
	}
	if o.Gateway.Public != nil && o.TLS == nil {
		return errors.New("spec.gateway.public needs HTTPS and a public DNS zone, and the cluster has neither: give it spec.dns")
	}
	if impl != "" {
		// Before the Gateway that refers to it: Portus stops serving
		// HTTPS on a port whose CA reference resolves to nothing.
		if _, err := SyncClientCA(ctx, k, clientTrustBundles(c)); err != nil {
			return fmt.Errorf("spec.gateway.clientCertificates: %w", err)
		}
	}
	var ai *v1alpha1.PortusAIGateway
	if impl == v1alpha1.GatewayPortus {
		ai = o.Gateway.AI
	}
	if err := ensureWebhookSecret(ctx, k, ai, randomReader); err != nil {
		return fmt.Errorf("the ledger's webhook Secret: %w", err)
	}
	if o.TLS != nil {
		cfg, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
		if err != nil {
			return err
		}
		d, err := dynamic.NewForConfig(cfg)
		if err != nil {
			return err
		}
		if err := retryFailedCertificate(ctx, d, f.log(), time.Now()); err != nil {
			return err
		}
	}
	if err := f.Installer(kubeconfig).Apply(ctx, cs...); err != nil {
		return err
	}
	if !gatewayOnly {
		// Before the ledger's Secrets, which go into namespaces this creates.
		var ids []v1alpha1.NamespacedAccess
		if c.Spec.Access != nil {
			ids = c.Spec.Access.Namespaced
		}
		if err := grantNamespaced(ctx, k, ids, f.log()); err != nil {
			return fmt.Errorf("namespaced access: %w", err)
		}
		if err := shareRegistryLogin(ctx, k, c.Spec.Registry, f.log()); err != nil {
			return fmt.Errorf("the registry's login: %w", err)
		}
	}
	if impl != "" {
		if err := shareLedgerSecrets(ctx, k, ai, f.log()); err != nil {
			return fmt.Errorf("the ledger's Secrets: %w", err)
		}
		if err := publishGatewayClientCA(ctx, k, o.Gateway.BackendClientCert, 2*time.Minute); err != nil {
			return fmt.Errorf("spec.gateway.backendClientCertificate: %w", err)
		}
	}
	if !gatewayOnly {
		// After the platform chart, which no longer renders the stores.
		if err := f.removeOperators(ctx, kubeconfig, o.Operators); err != nil {
			return err
		}
	}
	if impl == "" {
		return nil
	}
	domain := c.Name + "." + c.Spec.DNS.Zone
	if err := ensurePodDNS(ctx, k, domain, GatewayServiceFQDN(impl)); err != nil {
		return fmt.Errorf("pod DNS: %w", err)
	}
	cfg, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	if err != nil {
		return err
	}
	start := time.Now()
	fmt.Fprintf(f.log(), "platform: waiting for *.%s to resolve to the gateway…\n", domain)
	if err := waitGatewayDNS(ctx, cfg, k, domain, impl, c.Spec.VPN != nil, 5*time.Minute); err != nil {
		return err
	}
	fmt.Fprintf(f.log(), "platform: *.%s resolves to the gateway (%s)\n", domain, time.Since(start).Round(time.Second))
	if gatewayOnly {
		// This path does not save the cluster's record, which must list
		// the public records k8scmdr owns.
		if len(publicNames(c)) > 0 {
			fmt.Fprintf(f.log(), "platform: spec.gateway.public's DNS records are not published yet: run `k8scmdr cluster bootstrap %s`\n", c.Name)
		}
		return nil
	}
	return f.syncPublicDNS(ctx, k, c, 5*time.Minute)
}

// applyGatewayAPI applies the Gateway API CRDs before the controller
// starts, so it sees the version the spec asks for.
func (f ForClusters) applyGatewayAPI(ctx context.Context, kubeconfig, version, channel string) error {
	start := time.Now()
	fmt.Fprintf(f.log(), "platform: gateway-api %s (%s)…\n", version, channel)
	manifest, err := gatewayAPIManifest(ctx, f.CacheDir, version, channel)
	if err != nil {
		return err
	}
	cfg, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	if err != nil {
		return err
	}
	d, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return err
	}
	n, err := applyGatewayAPI(ctx, d, manifest)
	if err != nil {
		return err
	}
	fmt.Fprintf(f.log(), "platform: gateway-api %s ready, %d CRDs (%s)\n", version, n, time.Since(start).Round(time.Second))
	return nil
}

func (f ForClusters) log() io.Writer {
	if f.Log == nil {
		return io.Discard
	}
	return f.Log
}

func kubeClient(kubeconfig string) (kubernetes.Interface, error) {
	cfg, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	if err != nil {
		return nil, err
	}
	return kubernetes.NewForConfig(cfg)
}

// ensureVPN creates the platform namespace and the WireGuard Secret, which
// the chart mounts but k8scmdr owns.
func ensureVPN(ctx context.Context, k kubernetes.Interface, v *v1alpha1.VPNSpec, impl v1alpha1.GatewayImplementation) (*VPNOptions, error) {
	gateway, err := GatewayIP(ctx, k, impl)
	if err != nil {
		return nil, err
	}
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: Namespace}}
	if _, err := k.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return nil, err
	}
	s := &vpn.Server{Kube: k, Namespace: Namespace, CIDR: v.ClientCIDR, Gateway: gateway}
	if s.CIDR == "" {
		s.CIDR = vpn.DefaultClientCIDR
	}
	if _, err := s.Ensure(ctx); err != nil {
		return nil, err
	}
	if _, err := s.ApplyInterface(ctx); err != nil {
		return nil, fmt.Errorf("restarting the VPN server for new interface settings: %w", err)
	}
	addr, err := s.ServerAddress()
	if err != nil {
		return nil, err
	}
	port := v.Port
	if port == 0 {
		port = vpn.ListenPort
	}
	return &VPNOptions{Port: port, Address: addr.String(), CIDR: s.CIDR, SourceRanges: v.SourceRanges, InterfaceVersion: s.InterfaceVersion()}, nil
}

// Teardown empties c before destroy.
func (f ForClusters) Teardown(ctx context.Context, c *v1alpha1.Cluster, kubeconfig string) error {
	// Before the load balancer goes, so no name points at an address AWS
	// may hand to someone else.
	if err := f.RemovePublicRecords(ctx, c); err != nil {
		return fmt.Errorf("public DNS records: %w", err)
	}
	return f.Installer(kubeconfig).Teardown(ctx)
}

// RemovePublicRecords deletes the public DNS records k8scmdr made for c
// (c.Status.PublicRecords). It needs no access to the cluster.
func (f ForClusters) RemovePublicRecords(ctx context.Context, c *v1alpha1.Cluster) error {
	if len(c.Status.PublicRecords) == 0 {
		return nil
	}
	if f.Records == nil {
		return errors.New("no DNS client to remove spec.gateway.public's records")
	}
	if err := f.Records.Sync(ctx, c.Status.HostedZoneID, nil, c.Status.PublicRecords); err != nil {
		return err
	}
	c.Status.PublicRecords = nil
	return nil
}

// admins are c's admins, its owner included; sandbox.Admins is the same
// list, which platform cannot import.
func admins(c *v1alpha1.Cluster) []string {
	out := slices.Clone(c.Spec.Admins)
	if c.Spec.Owner != "" && !slices.Contains(out, c.Spec.Owner) {
		out = append(out, c.Spec.Owner)
	}
	slices.Sort(out)
	return out
}

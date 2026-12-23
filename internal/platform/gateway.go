package platform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/mod/semver"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

// The versions this k8scmdr pins. A cluster spec overrides each.
const (
	PortusVersion = "0.6.1"
	EnvoyVersion  = "1.10.0"
	// GatewayAPIVersion is the release Portus PortusVersion is conformance
	// tested against.
	GatewayAPIVersion = "v1.7.0"
)

// GatewayService is the Service named k8scmdr-gateway that every sandbox
// hostname resolves to. Envoy creates it in its own namespace (EnvoyProxy
// fixes the name); for Portus, whose Services carry the Gateway's UID, the
// platform chart creates it beside the Gateway.
func GatewayService(impl v1alpha1.GatewayImplementation) (namespace, name string) {
	if impl == v1alpha1.GatewayEnvoy {
		return envoyNamespace, "k8scmdr-gateway"
	}
	return Namespace, "k8scmdr-gateway"
}

// GatewayServiceFQDN is GatewayService as a DNS name.
func GatewayServiceFQDN(impl v1alpha1.GatewayImplementation) string {
	ns, name := GatewayService(impl)
	return name + "." + ns + ".svc.cluster.local."
}

// GatewayIP is GatewayService's ClusterIP, or "" when the cluster has no
// gateway or its Service does not exist yet.
func GatewayIP(ctx context.Context, k kubernetes.Interface, impl v1alpha1.GatewayImplementation) (string, error) {
	if impl == "" {
		return "", nil
	}
	ns, name := GatewayService(impl)
	svc, err := k.CoreV1().Services(ns).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("the gateway's Service: %w", err)
	}
	return svc.Spec.ClusterIP, nil
}

const (
	envoyNamespace  = "envoy-gateway-system"
	portusNamespace = "portus-system"
)

// PublicGateway is the Gateway in Namespace that spec.gateway.public's
// routes attach to, and PublicService the load balancer in front of it.
const (
	PublicGateway = "public"
	PublicService = "k8scmdr-public-gateway"
)

// DefaultGateway is what a sandbox gets on a cluster with no gateway when
// its Project names none.
const DefaultGateway = v1alpha1.GatewayPortus

// GatewayOptions is a gateway to install, versions filled in.
type GatewayOptions struct {
	Implementation v1alpha1.GatewayImplementation
	Version        string
	// APIVersion is the Gateway API release k8scmdr applies; empty leaves
	// the CRDs to the implementation's chart.
	APIVersion, APIChannel string
	// AI is Portus's AI gateway; nil leaves it off.
	AI *v1alpha1.PortusAIGateway
	// IDP turns on Portus's OIDC provider.
	IDP bool
	// ClientCA makes the HTTPS listener ask for client certificates,
	// trusting ClientCAConfigMap.
	ClientCA bool
	// BackendClientCert makes the Gateways present BackendClientSecret to
	// TLS backends.
	BackendClientCert bool
	// Public, if set, is spec.gateway.public: the Gateway PublicGateway and
	// its internet-facing load balancer.
	Public *v1alpha1.PublicGateway
	// Tags go on the public load balancer, as k=v,k=v.
	Tags string
}

// GatewayFor is impl with the versions c's spec pins, or this k8scmdr's.
func GatewayFor(c *v1alpha1.Cluster, impl v1alpha1.GatewayImplementation) GatewayOptions {
	g := GatewayOptions{Implementation: impl, APIChannel: "experimental"}
	spec := c.Spec.Gateway
	if spec == nil {
		spec = &v1alpha1.GatewaySpec{}
	}
	if spec.API != nil {
		g.APIVersion = spec.API.Version
		if spec.API.Channel != "" {
			g.APIChannel = spec.API.Channel
		}
	}
	g.ClientCA = spec.ClientCertificates != nil
	g.BackendClientCert = spec.BackendClientCertificate != nil
	g.Public = spec.Public
	switch impl {
	case v1alpha1.GatewayPortus:
		g.Version = PortusVersion
		if p := spec.Portus; p != nil {
			if p.Version != "" {
				g.Version = p.Version
			}
			g.AI = p.AIGateway
			g.IDP = p.IDP != nil
		}
		if g.APIVersion == "" {
			g.APIVersion = GatewayAPIVersion
		}
	case v1alpha1.GatewayEnvoy:
		g.Version = EnvoyVersion
		if spec.Envoy != nil {
			g.Version = spec.Envoy.Version
		}
		if spec.API != nil && g.APIVersion == "" {
			g.APIVersion = GatewayAPIVersion
		}
	}
	return g
}

func (g GatewayOptions) validate() error {
	if g.Implementation == v1alpha1.GatewayPortus && g.APIChannel != "experimental" {
		return fmt.Errorf("portus needs the experimental Gateway API channel, not %s", g.APIChannel)
	}
	// portusOnly checks the spec; this checks the gateway actually being
	// installed, which EnsureGateway picks from the sandbox's Project.
	if g.ClientCA && g.Implementation != v1alpha1.GatewayPortus {
		return fmt.Errorf("spec.gateway.clientCertificates needs the Portus gateway, not %s", g.Implementation)
	}
	if g.BackendClientCert && g.Implementation != v1alpha1.GatewayPortus {
		return fmt.Errorf("spec.gateway.backendClientCertificate needs the Portus gateway, not %s", g.Implementation)
	}
	if g.Public != nil && g.Implementation != v1alpha1.GatewayPortus {
		return fmt.Errorf("spec.gateway.public needs the Portus gateway, not %s", g.Implementation)
	}
	// "-0" is the lowest pre-release, so 0.7.0-rc.1 qualifies.
	if g.IDP && semver.Compare(semverOf(g.Version), "v0.7.0-0") < 0 {
		return fmt.Errorf("portus's idp needs Portus 0.7.0 or later, not %s: set spec.gateway.portus.version", g.Version)
	}
	return nil
}

// portusOnly refuses Portus-only settings unless the spec names Portus, so
// they never depend on which gateway the first sandbox happens to install.
// The CRD's CEL rule says the same; this catches records saved before it.
func portusOnly(g *v1alpha1.GatewaySpec) error {
	if g == nil || g.Implementation == v1alpha1.GatewayPortus {
		return nil
	}
	for _, f := range []struct {
		name string
		set  bool
	}{
		{"clientCertificates", g.ClientCertificates != nil},
		{"backendClientCertificate", g.BackendClientCertificate != nil},
		{"public", g.Public != nil},
		{"portus.aiGateway", g.Portus != nil && g.Portus.AIGateway != nil},
		{"portus.idp", g.Portus != nil && g.Portus.IDP != nil},
	} {
		if f.set {
			return fmt.Errorf("spec.gateway.%s needs spec.gateway.implementation: portus; set it, then run `k8scmdr cluster up`", f.name)
		}
	}
	return nil
}

// semverOf is version with the "v" golang.org/x/mod/semver wants.
func semverOf(version string) string {
	if strings.HasPrefix(version, "v") {
		return version
	}
	return "v" + version
}

// InstalledGateway is the implementation the cluster runs, or "" for none.
func InstalledGateway(ctx context.Context, k kubernetes.Interface) (v1alpha1.GatewayImplementation, error) {
	var found []v1alpha1.GatewayImplementation
	for impl, ns := range map[v1alpha1.GatewayImplementation]string{v1alpha1.GatewayPortus: portusNamespace, v1alpha1.GatewayEnvoy: envoyNamespace} {
		_, err := k.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		found = append(found, impl)
	}
	switch len(found) {
	case 0:
		return "", nil
	case 1:
		return found[0], nil
	}
	return "", errors.New("the cluster runs both Portus and Envoy; remove one")
}

// pickGateway decides what a cluster running installed gets when want is
// asked for ("" for no preference), and whether that is an install.
func pickGateway(installed, want v1alpha1.GatewayImplementation) (v1alpha1.GatewayImplementation, bool, error) {
	switch {
	case installed == "" && want == "":
		return DefaultGateway, true, nil
	case installed == "":
		return want, true, nil
	case want == "" || want == installed:
		return installed, false, nil
	}
	return "", false, fmt.Errorf("the cluster runs the %s gateway, not %s; a cluster runs one, so use another cluster for this", installed, want)
}

// component is the implementation's Helm release.
func (g GatewayOptions) component() Component {
	if g.Implementation == v1alpha1.GatewayEnvoy {
		return Component{
			Release:   "envoy-gateway",
			Namespace: envoyNamespace,
			Chart:     "oci://docker.io/envoyproxy/gateway-helm",
			Version:   g.Version,
		}
	}
	return Component{
		Release:   "portus-gateway",
		Namespace: portusNamespace,
		Chart:     "oci://ghcr.io/portus-gateway/charts/portus-gateway",
		Version:   g.Version,
		Values: map[string]any{
			// Nothing outside the cluster reaches the gateway directly:
			// laptops come in over the VPN or `connect`, and a LoadBalancer
			// would get a public ELB from the in-tree AWS provider.
			"dataplane": map[string]any{
				"service":            map[string]any{"type": "ClusterIP"},
				"replicasPerGateway": 1,
			},
			"aiGateway": g.aiValues(),
			// Always set, so removing idp from the spec turns it off.
			// Charts before 0.7.0 have no idp and ignore it.
			"idp": map[string]any{"enabled": g.IDP},
		},
	}
}

// aiValues are the Portus chart's aiGateway values. They are always set, so
// removing aiGateway from the spec turns it off.
func (g GatewayOptions) aiValues() map[string]any {
	if g.AI == nil {
		return map[string]any{"enabled": false}
	}
	ledger := map[string]any{}
	if w := g.AI.Webhook; w != nil {
		name, key := webhookSecret(w)
		ledger["webhook"] = map[string]any{"url": w.URL, "secretName": name, "secretKey": key}
	}
	issuers := g.AI.JWTIssuers
	if issuers == nil {
		issuers = []string{}
	}
	return map[string]any{
		"enabled": true,
		"ledger":  ledger,
		"jwt":     map[string]any{"issuers": issuers},
	}
}

// values are the platform chart's gateway values.
func (g GatewayOptions) values() map[string]any {
	if g.Implementation == "" {
		return map[string]any{"implementation": "", "service": ""}
	}
	ai := map[string]any{"enabled": false}
	if g.Implementation == v1alpha1.GatewayPortus && g.AI != nil {
		clients := g.AI.LedgerClients
		if clients == nil {
			clients = []string{}
		}
		ai = map[string]any{"enabled": true, "ledgerClients": clients}
	}
	return map[string]any{
		"implementation":           string(g.Implementation),
		"service":                  GatewayServiceFQDN(g.Implementation),
		"aiGateway":                ai,
		"portusNamespace":          portusNamespace,
		"clientCA":                 g.ClientCA,
		"backendClientCertificate": g.BackendClientCert,
		"public":                   g.publicValues(),
	}
}

// publicValues are the platform chart's gateway.public values. Always set,
// so removing public from the spec removes the Gateway and load balancer.
func (g GatewayOptions) publicValues() map[string]any {
	p := g.Public
	if p == nil {
		return map[string]any{"enabled": false}
	}
	hosts := make([]any, 0, len(p.Hostnames))
	for _, h := range p.Hostnames {
		hosts = append(hosts, map[string]any{"name": h.Name, "namespaces": h.Namespaces, "passthrough": h.TLS == v1alpha1.PublicTLSPassthrough})
	}
	ranges := p.SourceRanges
	if ranges == nil {
		ranges = []string{}
	}
	return map[string]any{"enabled": true, "hostnames": hosts, "sourceRanges": ranges, "tags": g.Tags}
}

// gatewayAPIURL is the release manifest for version and channel.
func gatewayAPIURL(version, channel string) string {
	return fmt.Sprintf("https://github.com/kubernetes-sigs/gateway-api/releases/download/%s/%s-install.yaml", version, channel)
}

// gatewayAPIManifest returns the release manifest, downloaded once into
// cacheDir.
func gatewayAPIManifest(ctx context.Context, cacheDir, version, channel string) ([]byte, error) {
	path := filepath.Join(cacheDir, "gateway-api", version, channel+"-install.yaml")
	if b, err := os.ReadFile(path); err == nil {
		return b, nil
	}
	url := gatewayAPIURL(version, channel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := (&http.Client{Timeout: 2 * time.Minute}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	return b, os.WriteFile(path, b, 0o644)
}

var crdGVR = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}

// applyGatewayAPI server-side applies the Gateway API CRDs of version and
// channel, as upstream recommends: it takes them over from whatever
// installed them before, and upgrades them in place.
func applyGatewayAPI(ctx context.Context, d dynamic.Interface, manifest []byte) (int, error) {
	dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(manifest), 4096)
	n := 0
	for {
		var obj unstructured.Unstructured
		if err := dec.Decode(&obj.Object); err != nil {
			if errors.Is(err, io.EOF) {
				return n, nil
			}
			return n, err
		}
		if obj.Object == nil {
			continue
		}
		if obj.GetKind() != "CustomResourceDefinition" {
			// The experimental channel also ships a ValidatingAdmissionPolicy
			// and its binding in older releases; only the CRDs matter here.
			continue
		}
		body, err := obj.MarshalJSON()
		if err != nil {
			return n, err
		}
		force := true
		if _, err := d.Resource(crdGVR).Patch(ctx, obj.GetName(), types.ApplyPatchType, body,
			metav1.PatchOptions{FieldManager: "k8scmdr", Force: &force}); err != nil {
			return n, fmt.Errorf("%s: %w", obj.GetName(), err)
		}
		n++
	}
}

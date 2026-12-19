package platform

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

func TestComponentsOrderAndPins(t *testing.T) {
	var names []string
	for _, c := range Components(Options{Cluster: "dev", Zone: "sbx.example.com", Gateway: portus}) {
		names = append(names, c.Release)
		if c.Chart != "" && c.Version == "" {
			t.Errorf("%s: chart is not pinned", c.Release)
		}
	}
	// CRDs (cert-manager, the gateway) before the objects that use them.
	if got := strings.Join(names, ","); got != "cert-manager,portus-gateway,zot,k8scmdr-platform" {
		t.Fatalf("order = %s", got)
	}
}

func TestZotListensOnTheMirrorNodePort(t *testing.T) {
	for _, c := range Components(Options{}) {
		if c.Release != "zot" {
			continue
		}
		svc := c.Values["service"].(map[string]any)
		if svc["nodePort"] != RegistryNodePort || svc["type"] != "NodePort" {
			t.Fatalf("zot service = %v; nodes pull from localhost:%d", svc, RegistryNodePort)
		}
		return
	}
	t.Fatal("no zot component")
}

// render is the platform chart for o, after checking every document in it
// is an object with a kind and an apiVersion.
func render(t *testing.T, o Options) string {
	t.Helper()
	for _, c := range Components(o) {
		if c.Release == "k8scmdr-platform" {
			out, err := Render(c)
			if err != nil {
				t.Fatal(err)
			}
			dec := utilyaml.NewYAMLOrJSONDecoder(strings.NewReader(out), 4096)
			for i := 0; ; i++ {
				var u unstructured.Unstructured
				if err := dec.Decode(&u.Object); errors.Is(err, io.EOF) {
					break
				} else if err != nil {
					t.Fatalf("document %d: %v\n%s", i, err, out)
				}
				if u.Object != nil && (u.GetKind() == "" || u.GetAPIVersion() == "") {
					t.Fatalf("document %d has no kind or apiVersion: %v", i, u.Object)
				}
			}
			return out
		}
	}
	t.Fatal("no k8scmdr-platform component")
	return ""
}

func TestPlatformChartWithoutTLS(t *testing.T) {
	out := render(t, Options{Cluster: "dev", Zone: "sbx.example.com", Gateway: portus})
	for _, want := range []string{`hostname: "*.dev.sbx.example.com"`, "type: ClusterIP", "gatewayClassName: portus-gateway"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, unwanted := range []string{"type: LoadBalancer", "kind: Certificate", "protocol: HTTPS"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("unexpected %q: a LoadBalancer here would be a public ELB", unwanted)
		}
	}
}

func TestPlatformChartWithTLS(t *testing.T) {
	out := render(t, Options{
		Cluster: "dev",
		Zone:    "sbx.example.com",
		Gateway: portus,
		TLS:     &TLSOptions{Email: "ops@example.com", HostedZoneID: "Z123", Region: "eu-west-2", Role: "arn:aws:iam::111122223333:role/k8scmdr-dev-acme", Staging: true},
	})
	for _, want := range []string{
		"kind: Certificate",
		`- "*.dev.sbx.example.com"`,
		"protocol: HTTPS",
		"acme-staging-v02",
		`hostedZoneID: "Z123"`,
		`role: "arn:aws:iam::111122223333:role/k8scmdr-dev-acme"`,
		"serviceAccountRef:\n                  name: k8scmdr-acme",
		"resources: [serviceaccounts/token]\n    resourceNames: [k8scmdr-acme]",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	// cert-manager has no AWS role of its own, and must not hand one to
	// every namespace's Issuers.
	if v := Components(Options{})[0].Values; v["extraArgs"] != nil {
		t.Errorf("cert-manager extraArgs = %v", v["extraArgs"])
	}
}

func TestPlatformChartWithVPN(t *testing.T) {
	out := render(t, Options{Cluster: "dev", Zone: "sbx.example.com", Gateway: portus, VPN: &VPNOptions{InterfaceVersion: "3",
		Port: 51820, Address: "10.99.0.1/24", CIDR: "10.99.0.0/24",
		SourceRanges: []string{"203.0.113.0/24"},
		Tags:         map[string]string{"owner": "me", "team": "eng"},
	}})
	for _, want := range []string{
		"type: LoadBalancer", "protocol: UDP", "externalTrafficPolicy: Local",
		`aws-load-balancer-type: nlb`,
		`aws-load-balancer-additional-resource-tags: "owner=me,team=eng"`,
		`loadBalancerSourceRanges: ["203.0.113.0/24"]`,
		`aws-load-balancer-cross-zone-load-balancing-enabled: "true"`,
		`name regex (.*\.)?dev\.sbx\.example\.com\.?$ k8scmdr-gateway.k8scmdr-system.svc.cluster.local.`,
		"secretName: k8scmdr-wireguard",
		"name: k8scmdr-gateway", // the fixed Service name DNS points at
		"gatewayClassName: portus-gateway",
		"gateway.portus.dev/name: sandboxes",
		`hostnames: ["registry.dev.sbx.example.com"]`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestWithPodDNS(t *testing.T) {
	base := ".:53 {\n    forward . /etc/resolv.conf\n}\n"
	gw := GatewayServiceFQDN(v1alpha1.GatewayPortus)
	once := WithPodDNS(base, "dev.sbx.example.com", gw)
	if !strings.Contains(once, "dev.sbx.example.com:53 {") || !strings.HasPrefix(once, ".:53 {") {
		t.Fatalf("block missing:\n%s", once)
	}
	if twice := WithPodDNS(once, "dev.sbx.example.com", gw); twice != once {
		t.Fatalf("not idempotent:\n%s\n---\n%s", once, twice)
	}
	moved := WithPodDNS(once, "other.sbx.example.com", gw)
	if strings.Contains(moved, "dev.sbx.example.com") || strings.Count(moved, "k8scmdr (end)") != 1 {
		t.Fatalf("old block kept:\n%s", moved)
	}
}

var portus = GatewayFor(&v1alpha1.Cluster{}, v1alpha1.GatewayPortus)

func TestGatewayFor(t *testing.T) {
	if portus.Version != PortusVersion || portus.APIVersion != GatewayAPIVersion || portus.APIChannel != "experimental" {
		t.Errorf("portus = %+v", portus)
	}
	if g := GatewayFor(&v1alpha1.Cluster{}, v1alpha1.GatewayEnvoy); g.Version != EnvoyVersion || g.APIVersion != "" {
		t.Errorf("envoy leaves the CRDs to its chart: %+v", g)
	}
	pinned := &v1alpha1.Cluster{Spec: v1alpha1.ClusterSpec{Gateway: &v1alpha1.GatewaySpec{
		Portus: &v1alpha1.PortusSpec{Version: "0.5.0"},
		API:    &v1alpha1.GatewayAPISpec{Version: "v1.7.0"},
	}}}
	if g := GatewayFor(pinned, v1alpha1.GatewayPortus); g.Version != "0.5.0" || g.APIVersion != "v1.7.0" || g.APIChannel != "experimental" {
		t.Errorf("pinned = %+v", g)
	}
	if g := GatewayFor(pinned, v1alpha1.GatewayEnvoy); g.Version != EnvoyVersion || g.APIVersion != "v1.7.0" {
		t.Errorf("pinned envoy = %+v", g)
	}
}

func TestPickGateway(t *testing.T) {
	for _, c := range []struct {
		installed, want, got v1alpha1.GatewayImplementation
		install, err         bool
	}{
		{"", "", v1alpha1.GatewayPortus, true, false},
		{"", "envoy", "envoy", true, false},
		{"envoy", "", "envoy", false, false},
		{"envoy", "envoy", "envoy", false, false},
		{"portus", "envoy", "", false, true},
	} {
		got, install, err := pickGateway(c.installed, c.want)
		if got != c.got || install != c.install || (err != nil) != c.err {
			t.Errorf("pickGateway(%q, %q) = %q, %v, %v", c.installed, c.want, got, install, err)
		}
	}
}

func TestCleanClusterHasNoGateway(t *testing.T) {
	var names []string
	for _, c := range Components(Options{Cluster: "dev", Zone: "sbx.example.com"}) {
		names = append(names, c.Release)
	}
	if got := strings.Join(names, ","); got != "cert-manager,zot,k8scmdr-platform" {
		t.Errorf("order = %s", got)
	}
	out := render(t, Options{Cluster: "dev", Zone: "sbx.example.com", VPN: &VPNOptions{InterfaceVersion: "3", Port: 51820, Address: "10.99.0.1/24", CIDR: "10.99.0.0/24"}})
	for _, unwanted := range []string{"kind: Gateway", "kind: HTTPRoute", "rewrite stop", "envoy", "portus"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("a clean cluster renders %q", unwanted)
		}
	}
}

func TestPlatformChartWithEnvoy(t *testing.T) {
	envoy := GatewayFor(&v1alpha1.Cluster{}, v1alpha1.GatewayEnvoy)
	var names []string
	for _, c := range Components(Options{Cluster: "dev", Zone: "sbx.example.com", Gateway: envoy}) {
		names = append(names, c.Release)
	}
	if got := strings.Join(names, ","); got != "cert-manager,envoy-gateway,zot,k8scmdr-platform" {
		t.Errorf("order = %s", got)
	}
	out := render(t, Options{Cluster: "dev", Zone: "sbx.example.com", Gateway: envoy, VPN: &VPNOptions{InterfaceVersion: "3", Port: 51820, Address: "10.99.0.1/24", CIDR: "10.99.0.0/24"}})
	for _, want := range []string{"kind: EnvoyProxy", "gatewayClassName: k8scmdr", "k8scmdr-gateway.envoy-gateway-system.svc.cluster.local."} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(out, "portus") {
		t.Error("an Envoy cluster renders Portus objects")
	}
}

// Portus caps request bodies at 10 MiB unless told otherwise, which a
// registry push of any real image layer exceeds; Envoy has no such cap.
func TestRegistryRouteTakesLargeLayersOnPortus(t *testing.T) {
	o := Options{Cluster: "dev", Zone: "sbx.example.com", Gateway: portus}
	out := render(t, o)
	if !strings.Contains(out, "kind: RequestBodySizeLimitPolicy") || !strings.Contains(out, "maxBytes: 107374182400") {
		t.Fatalf("no body-size policy for the registry on Portus:\n%s", out)
	}
	o.Gateway = GatewayFor(&v1alpha1.Cluster{}, v1alpha1.GatewayEnvoy)
	if strings.Contains(render(t, o), "RequestBodySizeLimitPolicy") {
		t.Fatal("a Portus policy rendered for Envoy")
	}
}

func TestPortusAIGateway(t *testing.T) {
	ai := func(c *v1alpha1.Cluster) map[string]any {
		return GatewayFor(c, v1alpha1.GatewayPortus).component().Values["aiGateway"].(map[string]any)
	}
	if v := ai(&v1alpha1.Cluster{}); v["enabled"] != false {
		t.Errorf("off by default, and set so removing it turns it off: %v", v)
	}
	on := &v1alpha1.Cluster{Spec: v1alpha1.ClusterSpec{Gateway: &v1alpha1.GatewaySpec{Portus: &v1alpha1.PortusSpec{
		AIGateway: &v1alpha1.PortusAIGateway{
			Webhook:    &v1alpha1.PortusWebhook{URL: "http://hub.apps.svc:8080/events", SecretName: "events-hmac"},
			JWTIssuers: []string{"https://dex.dev.sbx.example.com"},
		},
	}}}}
	if g := GatewayFor(on, v1alpha1.GatewayPortus); g.Version != PortusVersion {
		t.Errorf("aiGateway alone keeps the pinned version: %q", g.Version)
	}
	v := ai(on)
	wh := v["ledger"].(map[string]any)["webhook"].(map[string]any)
	if v["enabled"] != true || wh["url"] != "http://hub.apps.svc:8080/events" || wh["secretName"] != "events-hmac" || wh["secretKey"] != "secret" {
		t.Errorf("values = %v", v)
	}
	if is := v["jwt"].(map[string]any)["issuers"].([]string); len(is) != 1 {
		t.Errorf("issuers = %v", is)
	}
	if v := ai(&v1alpha1.Cluster{Spec: v1alpha1.ClusterSpec{Gateway: &v1alpha1.GatewaySpec{Portus: &v1alpha1.PortusSpec{AIGateway: &v1alpha1.PortusAIGateway{}}}}}); v["enabled"] != true {
		t.Errorf("{} turns it on with no webhook: %v", v)
	}
}

func TestPortusIDP(t *testing.T) {
	portusWith := func(p *v1alpha1.PortusSpec) GatewayOptions {
		return GatewayFor(&v1alpha1.Cluster{Spec: v1alpha1.ClusterSpec{Gateway: &v1alpha1.GatewaySpec{Portus: p}}}, v1alpha1.GatewayPortus)
	}
	enabled := func(g GatewayOptions) any {
		return g.component().Values["idp"].(map[string]any)["enabled"]
	}
	if g := GatewayFor(&v1alpha1.Cluster{}, v1alpha1.GatewayPortus); enabled(g) != false {
		t.Error("off by default, and set so removing it turns it off")
	}
	for _, version := range []string{"0.7.0-rc.1", "0.7.0", "v0.8.2"} {
		g := portusWith(&v1alpha1.PortusSpec{Version: version, IDP: &v1alpha1.PortusIDP{}})
		if enabled(g) != true {
			t.Errorf("%s: {} turns it on", version)
		}
		if err := g.validate(); err != nil {
			t.Errorf("%s: %v", version, err)
		}
	}
	for _, version := range []string{"0.6.1", "v0.6.9"} {
		g := portusWith(&v1alpha1.PortusSpec{Version: version, IDP: &v1alpha1.PortusIDP{}})
		if err := g.validate(); err == nil {
			t.Errorf("%s: an idp on a Portus without one is accepted", version)
		}
	}
}

// With the AI gateway on, the platform owns the ledger's NetworkPolicy:
// data planes from any namespace, and the listed clients on HTTP only.
func TestLedgerNetworkPolicy(t *testing.T) {
	o := Options{Cluster: "dev", Zone: "sbx.example.com", Gateway: portus}
	if strings.Contains(render(t, o), "k8scmdr-ledger") {
		t.Fatal("a ledger policy without the AI gateway")
	}
	o.Gateway = GatewayFor(&v1alpha1.Cluster{Spec: v1alpha1.ClusterSpec{Gateway: &v1alpha1.GatewaySpec{Portus: &v1alpha1.PortusSpec{
		AIGateway: &v1alpha1.PortusAIGateway{LedgerClients: []string{"apps"}},
	}}}}, v1alpha1.GatewayPortus)
	out := render(t, o)
	for _, want := range []string{
		"name: k8scmdr-ledger", "namespace: portus-system",
		"app.kubernetes.io/component: dataplane", "port: 9444",
		`kubernetes.io/metadata.name: "apps"`, "port: 8083",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

// Zot's 60s default cuts off large layer uploads and slow pulls.
func TestZotAllowsLongTransfers(t *testing.T) {
	for _, config := range []string{zotConfig, zotPushAuthConfig} {
		var cfg struct {
			HTTP struct {
				ReadTimeout  string `json:"readTimeout"`
				WriteTimeout string `json:"writeTimeout"`
			} `json:"http"`
		}
		if err := json.Unmarshal([]byte(config), &cfg); err != nil {
			t.Fatal(err)
		}
		for _, d := range []string{cfg.HTTP.ReadTimeout, cfg.HTTP.WriteTimeout} {
			if v, err := time.ParseDuration(d); err != nil || v < 30*time.Minute {
				t.Errorf("zot timeouts = %+v, want at least 30m each", cfg.HTTP)
			}
		}
	}
}

func TestNamespacedAccessRoles(t *testing.T) {
	out := render(t, Options{Cluster: "dev", Zone: "sbx.example.com", Gateway: GatewayFor(&v1alpha1.Cluster{}, v1alpha1.GatewayPortus)})
	for _, want := range []string{
		"name: k8scmdr-namespaced\n",
		`rbac.authorization.k8s.io/aggregate-to-admin: "true"`,
		"name: k8scmdr-namespaced-platform-kinds",
		`k8scmdr.dev/aggregate-to-namespaced: "true"`,
		"apiGroups: [portus-gateway.dev]",
		"apiGroups: [postgresql.cnpg.io]",
		"resources: [httproutes,",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("platform chart lacks %q", want)
		}
	}
	// Gateways stay the platform's: only routes onto the shared one.
	if strings.Contains(out, "resources: [gateways") {
		t.Error("namespaced identities may create Gateways")
	}
}

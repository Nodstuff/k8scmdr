package platform

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	r53types "github.com/aws/aws-sdk-go-v2/service/route53/types"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

func publicCluster(hosts ...v1alpha1.PublicHostname) *v1alpha1.Cluster {
	c := &v1alpha1.Cluster{Spec: v1alpha1.ClusterSpec{
		DNS:     v1alpha1.DNSSpec{Zone: "sbx.example.com"},
		Gateway: &v1alpha1.GatewaySpec{},
	}}
	c.Name = "dev"
	c.Status.HostedZoneID = "Z123"
	if len(hosts) > 0 {
		c.Spec.Gateway.Public = &v1alpha1.PublicGateway{Hostnames: hosts}
	}
	return c
}

func TestPublicGatewayInTheChart(t *testing.T) {
	tls := &TLSOptions{Email: "ops@example.com", HostedZoneID: "Z123", Region: "eu-west-2", Role: "arn:aws:iam::111122223333:role/k8scmdr-dev-acme"}
	c := publicCluster(
		v1alpha1.PublicHostname{Name: "shop", Namespaces: []string{"shop"}},
		v1alpha1.PublicHostname{Name: "login", Namespaces: []string{"portus-system"}},
		v1alpha1.PublicHostname{Name: "peers", Namespaces: []string{"hub"}, TLS: v1alpha1.PublicTLSPassthrough},
	)
	g := GatewayFor(c, v1alpha1.GatewayPortus)
	g.Tags = "owner=me"
	out := render(t, Options{Cluster: "dev", Zone: "sbx.example.com", Gateway: g, TLS: tls})
	for _, want := range []string{
		"name: public",
		`hostname: "shop.dev.sbx.example.com"`,
		`values: ["shop"]`,
		`hostname: "login.dev.sbx.example.com"`,
		`values: ["portus-system"]`,
		"from: Selector",
		"name: k8scmdr-public-gateway",
		"type: LoadBalancer",
		"gateway.portus.dev/name: public",
		`aws-load-balancer-additional-resource-tags: "owner=me"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	// A passthrough name gets a TLS listener that takes only TLSRoutes and
	// holds no certificate; the other names keep HTTPS with the wildcard.
	peers := `    - name: "tls-peers"
      protocol: TLS
      port: 443
      hostname: "peers.dev.sbx.example.com"
      tls:
        mode: Passthrough
      allowedRoutes:
        kinds:
          - { group: gateway.networking.k8s.io, kind: TLSRoute }
        namespaces:
          from: Selector
          selector:
            matchExpressions:
              - key: kubernetes.io/metadata.name
                operator: In
                values: ["hub"]
`
	if !strings.Contains(out, peers) {
		t.Errorf("missing the passthrough listener:\n%s\nin:\n%s", peers, out)
	}
	if strings.Contains(out, `"https-peers"`) {
		t.Error("a passthrough name also got an HTTPS listener")
	}
	if n := strings.Count(out, "mode: Terminate"); n != 3 {
		t.Errorf("%d Terminate listeners, want 3 (sandboxes https, shop, login)", n)
	}
	// A public listener must never take routes from every namespace: the
	// sandboxes Gateway's two listeners are the only "from: All".
	if n := strings.Count(out, "from: All"); n != 2 {
		t.Errorf("%d listeners take routes from all namespaces, want 2 (sandboxes only)", n)
	}

	for name, o := range map[string]Options{
		"no public": {Cluster: "dev", Zone: "sbx.example.com", Gateway: GatewayFor(publicCluster(), v1alpha1.GatewayPortus), TLS: tls},
		"no TLS":    {Cluster: "dev", Zone: "sbx.example.com", Gateway: g},
		"envoy":     {Cluster: "dev", Zone: "sbx.example.com", Gateway: GatewayFor(c, v1alpha1.GatewayEnvoy), TLS: tls},
	} {
		if got := render(t, o); strings.Contains(got, "k8scmdr-public-gateway") || strings.Contains(got, "type: LoadBalancer") {
			t.Errorf("%s: rendered a public load balancer", name)
		}
	}
}

type fakeRoute53 struct {
	records map[string]string // name → CNAME target
	changes []r53types.Change
}

func (f *fakeRoute53) ChangeResourceRecordSets(_ context.Context, in *route53.ChangeResourceRecordSetsInput, _ ...func(*route53.Options)) (*route53.ChangeResourceRecordSetsOutput, error) {
	for _, ch := range in.ChangeBatch.Changes {
		f.changes = append(f.changes, ch)
		name := strings.TrimSuffix(aws.ToString(ch.ResourceRecordSet.Name), ".")
		if ch.Action == r53types.ChangeActionDelete {
			delete(f.records, name)
		} else {
			f.records[name] = aws.ToString(ch.ResourceRecordSet.ResourceRecords[0].Value)
		}
	}
	return &route53.ChangeResourceRecordSetsOutput{}, nil
}

func (f *fakeRoute53) ListResourceRecordSets(_ context.Context, in *route53.ListResourceRecordSetsInput, _ ...func(*route53.Options)) (*route53.ListResourceRecordSetsOutput, error) {
	out := &route53.ListResourceRecordSetsOutput{}
	// Route53 lists from the start name onwards, so a missing name returns
	// the next one: the caller must check.
	var names []string
	for n := range f.records {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		if n >= aws.ToString(in.StartRecordName) {
			out.ResourceRecordSets = append(out.ResourceRecordSets, r53types.ResourceRecordSet{
				Name: aws.String(n + "."), Type: r53types.RRTypeCname, TTL: aws.Int64(60),
				ResourceRecords: []r53types.ResourceRecord{{Value: aws.String(f.records[n])}},
			})
			break
		}
	}
	return out, nil
}

func TestSyncPublicDNS(t *testing.T) {
	const lb = "abc.elb.eu-west-2.amazonaws.com"
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: PublicService, Namespace: Namespace}}
	svc.Status.LoadBalancer.Ingress = []corev1.LoadBalancerIngress{{Hostname: lb}}
	k := fake.NewClientset(svc)
	r53 := &fakeRoute53{records: map[string]string{
		"other.dev.sbx.example.com": "elsewhere", // someone else's: never touched
	}}
	f := ForClusters{Log: io.Discard, Records: Route53Records{Client: r53}}
	ctx := context.Background()

	c := publicCluster(
		v1alpha1.PublicHostname{Name: "shop", Namespaces: []string{"shop"}},
		v1alpha1.PublicHostname{Name: "login", Namespaces: []string{"portus-system"}},
	)
	if err := f.syncPublicDNS(ctx, k, c, time.Second); err != nil {
		t.Fatal(err)
	}
	if got := c.Status.PublicRecords; !slices.Equal(got, []string{"login.dev.sbx.example.com", "shop.dev.sbx.example.com"}) {
		t.Fatalf("PublicRecords = %v", got)
	}
	if r53.records["shop.dev.sbx.example.com"] != lb || r53.records["login.dev.sbx.example.com"] != lb {
		t.Fatalf("records = %v", r53.records)
	}

	// Dropping a name deletes only that one; the stranger's record stays.
	c.Spec.Gateway.Public.Hostnames = c.Spec.Gateway.Public.Hostnames[:1]
	if err := f.syncPublicDNS(ctx, k, c, time.Second); err != nil {
		t.Fatal(err)
	}
	if _, ok := r53.records["login.dev.sbx.example.com"]; ok {
		t.Error("login's record outlived its hostname")
	}
	if r53.records["other.dev.sbx.example.com"] != "elsewhere" {
		t.Error("deleted a record k8scmdr did not make")
	}

	// Teardown removes the rest.
	if err := f.Records.Sync(ctx, "Z123", nil, c.Status.PublicRecords); err != nil {
		t.Fatal(err)
	}
	if _, ok := r53.records["shop.dev.sbx.example.com"]; ok || len(r53.records) != 1 {
		t.Errorf("after teardown: %v", r53.records)
	}

	// Without a DNS client, a cluster with public names fails rather than
	// leaving them unpublished or stale.
	if err := (ForClusters{Log: io.Discard}).syncPublicDNS(ctx, k, publicCluster(v1alpha1.PublicHostname{Name: "shop", Namespaces: []string{"shop"}}), time.Second); err == nil {
		t.Error("synced public names with no DNS client")
	}
}

func TestPublicAddressWaitsThenGivesUp(t *testing.T) {
	k := fake.NewClientset(&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: PublicService, Namespace: Namespace}})
	if _, err := publicAddress(context.Background(), k, 0); err == nil || !strings.Contains(err.Error(), "no load balancer address") {
		t.Errorf("err = %v", err)
	}
}

func TestPortusOnlySettingsNeedPortusNamed(t *testing.T) {
	for name, g := range map[string]*v1alpha1.GatewaySpec{
		"clientCertificates":       {ClientCertificates: &v1alpha1.ClientCertificates{TrustBundles: []string{"ca"}}},
		"backendClientCertificate": {Implementation: v1alpha1.GatewayEnvoy, BackendClientCertificate: &v1alpha1.BackendClientCertificate{}},
		"public":                   {Public: &v1alpha1.PublicGateway{}},
		"portus.aiGateway":         {Portus: &v1alpha1.PortusSpec{AIGateway: &v1alpha1.PortusAIGateway{}}},
		"portus.idp":               {Implementation: v1alpha1.GatewayEnvoy, Portus: &v1alpha1.PortusSpec{IDP: &v1alpha1.PortusIDP{}}},
	} {
		if err := portusOnly(g); err == nil || !strings.Contains(err.Error(), "spec.gateway."+name+" needs") {
			t.Errorf("%s without implementation: portus: %v", name, err)
		}
		g.Implementation = v1alpha1.GatewayPortus
		if err := portusOnly(g); err != nil {
			t.Errorf("%s with portus: %v", name, err)
		}
	}
	if err := portusOnly(&v1alpha1.GatewaySpec{Portus: &v1alpha1.PortusSpec{Version: "0.6.1"}}); err != nil {
		t.Errorf("a version pin is for whichever gateway the cluster gets: %v", err)
	}
}

// The record names Portus but a sandbox's Project or `cluster gateway NAME
// envoy` installs Envoy on a cluster with no gateway yet.
func TestPortusOnlySettingsRefusedOnEnvoy(t *testing.T) {
	for name, g := range map[string]*v1alpha1.GatewaySpec{
		"clientCertificates":       {ClientCertificates: &v1alpha1.ClientCertificates{TrustBundles: []string{"ca"}}},
		"backendClientCertificate": {BackendClientCertificate: &v1alpha1.BackendClientCertificate{}},
		"public":                   {Public: &v1alpha1.PublicGateway{}},
	} {
		g.Implementation = v1alpha1.GatewayPortus
		c := &v1alpha1.Cluster{Spec: v1alpha1.ClusterSpec{Gateway: g}}
		if err := GatewayFor(c, v1alpha1.GatewayEnvoy).validate(); err == nil || !strings.Contains(err.Error(), "spec.gateway."+name+" needs the Portus gateway") {
			t.Errorf("%s on Envoy: %v", name, err)
		}
		if err := GatewayFor(c, v1alpha1.GatewayPortus).validate(); err != nil {
			t.Errorf("%s on Portus: %v", name, err)
		}
	}
}

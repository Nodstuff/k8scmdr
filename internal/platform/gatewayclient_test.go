package platform

import (
	"context"
	"strings"
	"testing"
	"time"

	certv1 "k8s.io/api/certificates/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/yaml"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

// gateways are the rendered Gateways by name.
func gateways(t *testing.T, out string) map[string]map[string]any {
	t.Helper()
	gs := map[string]map[string]any{}
	for _, doc := range strings.Split(out, "\n---") {
		var o map[string]any
		if err := yaml.Unmarshal([]byte(doc), &o); err != nil {
			t.Fatalf("%v in:\n%s", err, doc)
		}
		if o["kind"] == "Gateway" {
			gs[o["metadata"].(map[string]any)["name"].(string)] = o
		}
	}
	return gs
}

func dig(o map[string]any, path ...string) any {
	var v any = o
	for _, p := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[p]
	}
	return v
}

func TestBackendClientCertificateOnBothGateways(t *testing.T) {
	tls := &TLSOptions{Email: "ops@example.com", HostedZoneID: "Z123", Region: "eu-west-2", Role: "arn:aws:iam::111122223333:role/k8scmdr-dev-acme"}
	c := publicCluster(v1alpha1.PublicHostname{Name: "shop", Namespaces: []string{"shop"}})
	c.Spec.Gateway.ClientCertificates = &v1alpha1.ClientCertificates{TrustBundles: []string{"a"}}
	c.Spec.Gateway.BackendClientCertificate = &v1alpha1.BackendClientCertificate{}
	o := Options{Cluster: "dev", Zone: "sbx.example.com", Gateway: GatewayFor(c, v1alpha1.GatewayPortus), TLS: tls}
	out := render(t, o)

	gs := gateways(t, out)
	for _, name := range []string{"sandboxes", "public"} {
		if got := dig(gs[name], "spec", "tls", "backend", "clientCertificateRef", "name"); got != "gateway-client-tls" {
			t.Errorf("%s: backend clientCertificateRef = %v", name, got)
		}
	}
	if dig(gs["sandboxes"], "spec", "tls", "frontend", "default") == nil {
		t.Error("the backend certificate dropped the frontend validation")
	}
	for _, want := range []string{"secretName: gateway-client-tls", `- "spiffe://dev/k8scmdr-system/gateway"`, "usages: [client auth, digital signature]", "isCA: true", "rotationPolicy: Never"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}

	o.Gateway = GatewayFor(publicCluster(v1alpha1.PublicHostname{Name: "shop", Namespaces: []string{"shop"}}), v1alpha1.GatewayPortus)
	out = render(t, o)
	if strings.Contains(out, "backend:") || strings.Contains(out, "gateway-client") {
		t.Error("a backend certificate without spec.gateway.backendClientCertificate")
	}
	if err := GatewayFor(c, v1alpha1.GatewayEnvoy).validate(); err == nil {
		t.Error("backendClientCertificate accepted on Envoy")
	}
}

func caSecret(pem string) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: gatewayClientCASecret, Namespace: Namespace}, Data: map[string][]byte{"ca.crt": []byte(pem)}}
}

func TestPublishGatewayClientCA(t *testing.T) {
	ctx := context.Background()
	k := fake.NewClientset(caSecret("CA-1\n"))
	bundle := func() string {
		t.Helper()
		ctb, err := k.CertificatesV1().ClusterTrustBundles().Get(ctx, GatewayClientCA, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return ctb.Spec.TrustBundle
	}
	if err := publishGatewayClientCA(ctx, k, true, time.Second); err != nil || bundle() != "CA-1" {
		t.Fatalf("first publish: err %v", err)
	}
	if _, err := k.CoreV1().Secrets(Namespace).Update(ctx, caSecret("CA-2"), metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := publishGatewayClientCA(ctx, k, true, time.Second); err != nil || bundle() != "CA-2" {
		t.Fatalf("renewed CA not published: err %v", err)
	}
	if err := publishGatewayClientCA(ctx, k, false, time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := k.CertificatesV1().ClusterTrustBundles().Get(ctx, GatewayClientCA, metav1.GetOptions{}); err == nil {
		t.Error("turned off, the bundle is still there")
	}
}

func TestPublishGatewayClientCAFailsClosed(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		k    *fake.Clientset
		on   bool
		want string
	}{
		{"CA never issued", fake.NewClientset(), true, "describe certificate gateway-client-ca"},
		{"CA issued empty", fake.NewClientset(caSecret(" ")), true, "describe certificate gateway-client-ca"},
		{"someone else's bundle", fake.NewClientset(caSecret("CA"), &certv1.ClusterTrustBundle{
			ObjectMeta: metav1.ObjectMeta{Name: GatewayClientCA}, Spec: certv1.ClusterTrustBundleSpec{TrustBundle: "theirs"},
		}), true, "k8scmdr did not make it"},
		{"someone else's bundle, turned off", fake.NewClientset(&certv1.ClusterTrustBundle{
			ObjectMeta: metav1.ObjectMeta{Name: GatewayClientCA}, Spec: certv1.ClusterTrustBundleSpec{TrustBundle: "theirs"},
		}), false, "k8scmdr did not make it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := publishGatewayClientCA(ctx, tc.k, tc.on, 50*time.Millisecond)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if ctb, err := tc.k.CertificatesV1().ClusterTrustBundles().Get(ctx, GatewayClientCA, metav1.GetOptions{}); err == nil && ctb.Spec.TrustBundle != "theirs" {
				t.Errorf("bundle written: %q", ctb.Spec.TrustBundle)
			}
		})
	}
}

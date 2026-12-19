package platform

import (
	"context"
	"strings"
	"testing"

	certv1 "k8s.io/api/certificates/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

func trustBundle(name, pem string) *certv1.ClusterTrustBundle {
	return &certv1.ClusterTrustBundle{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: certv1.ClusterTrustBundleSpec{TrustBundle: pem}}
}

func clientCA(t *testing.T, k *fake.Clientset) string {
	t.Helper()
	cm, err := k.CoreV1().ConfigMaps(Namespace).Get(context.Background(), ClientCAConfigMap, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return cm.Data[ClientCAKey]
}

func TestSyncClientCA(t *testing.T) {
	ctx := context.Background()
	k := fake.NewClientset(trustBundle("a", "PEM-A\n"), trustBundle("b", "PEM-B"))

	// The first copy creates the namespace too: it comes before the chart.
	if changed, err := SyncClientCA(ctx, k, []string{"a", "b"}); err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	if got := clientCA(t, k); got != "PEM-A\nPEM-B\n" {
		t.Errorf("ca.crt = %q, want both bundles in order", got)
	}
	if changed, _ := SyncClientCA(ctx, k, []string{"a", "b"}); changed {
		t.Error("an unchanged bundle rewrote the ConfigMap")
	}

	// A rotated CA reaches the copy.
	if _, err := k.CertificatesV1().ClusterTrustBundles().Update(ctx, trustBundle("a", "PEM-A2"), metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if changed, err := SyncClientCA(ctx, k, []string{"a", "b"}); err != nil || !changed {
		t.Fatalf("rotation: changed=%v err=%v", changed, err)
	}
	if got := clientCA(t, k); !strings.HasPrefix(got, "PEM-A2\n") {
		t.Errorf("ca.crt = %q after rotation", got)
	}

	// A missing or empty bundle leaves the last good copy: an empty one
	// would stop the gateway serving HTTPS.
	for _, names := range [][]string{{"a", "gone"}, {"empty"}} {
		k.CertificatesV1().ClusterTrustBundles().Create(ctx, trustBundle("empty", " "), metav1.CreateOptions{}) //nolint:errcheck // exists after the first pass
		if _, err := SyncClientCA(ctx, k, names); err == nil {
			t.Errorf("%v: no error", names)
		}
		if got := clientCA(t, k); !strings.HasPrefix(got, "PEM-A2\n") {
			t.Errorf("%v: the copy changed to %q", names, got)
		}
	}

	// No bundles: the copy goes.
	if changed, err := SyncClientCA(ctx, k, nil); err != nil || !changed {
		t.Fatalf("removal: changed=%v err=%v", changed, err)
	}
	if changed, err := SyncClientCA(ctx, k, nil); err != nil || changed {
		t.Errorf("removing again: changed=%v err=%v", changed, err)
	}
}

func TestSyncClientCARefusesAConfigMapItDidNotMake(t *testing.T) {
	k := fake.NewClientset(trustBundle("a", "PEM-A"), &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: ClientCAConfigMap, Namespace: Namespace},
		Data:       map[string]string{ClientCAKey: "someone else's"},
	})
	if _, err := SyncClientCA(context.Background(), k, []string{"a"}); err == nil {
		t.Fatal("overwrote a ConfigMap k8scmdr did not make")
	}
}

func TestClientCertificatesOnTheGateway(t *testing.T) {
	spec := &v1alpha1.GatewaySpec{ClientCertificates: &v1alpha1.ClientCertificates{TrustBundles: []string{"a"}}}
	c := &v1alpha1.Cluster{Spec: v1alpha1.ClusterSpec{Gateway: spec}}
	tls := &TLSOptions{Email: "ops@example.com", HostedZoneID: "Z123", Region: "eu-west-2", Role: "arn:aws:iam::111122223333:role/k8scmdr-dev-acme"}
	o := Options{Cluster: "dev", Zone: "sbx.example.com", Gateway: GatewayFor(c, v1alpha1.GatewayPortus), TLS: tls}
	out := render(t, o)
	for _, want := range []string{"frontend:", "default:", "mode: AllowInsecureFallback", "name: k8scmdr-client-ca"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	// No HTTPS listener, nothing to validate on.
	o.TLS = nil
	if strings.Contains(render(t, o), "frontend:") {
		t.Error("frontend validation without TLS")
	}
	o.TLS = tls
	o.Gateway = GatewayFor(&v1alpha1.Cluster{}, v1alpha1.GatewayPortus)
	if strings.Contains(render(t, o), "frontend:") {
		t.Error("frontend validation without clientCertificates")
	}
	if err := GatewayFor(c, v1alpha1.GatewayEnvoy).validate(); err == nil {
		t.Error("clientCertificates accepted on Envoy")
	}
}

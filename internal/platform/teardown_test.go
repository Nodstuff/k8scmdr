package platform

import (
	"context"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// The VPN server carries the teardown's own connection, so it goes last,
// after every volume, and nothing waits on the API once it is gone.
func TestTeardownKeepsTheVPNUntilLast(t *testing.T) {
	ns := func(n string) *corev1.Namespace { return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: n}} }
	dep := func(n string, labels map[string]string) *appsv1.Deployment {
		return &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: Namespace, Labels: labels}}
	}
	k := fake.NewClientset(
		ns("default"), ns("kube-system"), ns(Namespace), ns("sbx-demo"), ns("cert-manager"),
		dep("zot", map[string]string{"app.kubernetes.io/name": "zot"}),
		dep("k8scmdr-vpn", map[string]string{"app.kubernetes.io/name": "k8scmdr-vpn"}),
	)
	var order []string
	k.PrependReactor("*", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		switch a := a.(type) {
		case k8stesting.DeleteAction:
			order = append(order, "delete "+a.GetResource().Resource+" "+a.GetName())
		case k8stesting.DeleteCollectionAction:
			order = append(order, "deletecollection "+a.GetResource().Resource+" "+a.GetNamespace()+" "+a.GetListRestrictions().Labels.String())
		}
		return false, nil, nil
	})
	in := &Installer{Timeout: 2 * time.Second}
	if err := in.teardown(context.Background(), k, operatorClients{disc: k.Discovery(), dyn: newDynamic()}); err != nil {
		t.Fatal(err)
	}
	last := order[len(order)-1]
	if last != "delete namespaces "+Namespace {
		t.Fatalf("last step %q, want the platform namespace; all: %q", last, order)
	}
	for i, step := range order[:len(order)-1] {
		if step == "delete namespaces "+Namespace {
			t.Fatalf("platform namespace deleted at step %d of %q", i, order)
		}
	}
	want := "deletecollection deployments " + Namespace + " app.kubernetes.io/name!=k8scmdr-vpn"
	found := false
	for _, s := range order {
		found = found || s == want
	}
	if !found {
		t.Errorf("workloads not stopped with the VPN spared: %q", order)
	}
}

func TestOwnsNamespace(t *testing.T) {
	for name, want := range map[string]bool{
		"default": true, "kube-system": true, "kube-public": true, "kube-anything": true,
		"k8scmdr-system": true, "cert-manager": true, "envoy-gateway-system": true, "portus-system": true,
		"cnpg-system": true, "external-secrets": true,
		"sbx-demo": false, "app-demo": false, "kubernetes": false,
	} {
		if got := OwnsNamespace(name); got != want {
			t.Errorf("OwnsNamespace(%q) = %v, want %v", name, got, want)
		}
	}
}

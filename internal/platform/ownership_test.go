package platform

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

// TestOwnershipPolicy runs the chart's ValidatingAdmissionPolicy in a real
// kube-apiserver. It needs envtest's binaries:
//
//	go run sigs.k8s.io/controller-runtime/tools/setup-envtest@latest use 1.34.x -p path
//	KUBEBUILDER_ASSETS=<that path> go test ./internal/platform -run Ownership
func TestOwnershipPolicy(t *testing.T) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("set KUBEBUILDER_ASSETS to run against a real kube-apiserver")
	}
	env := &envtest.Environment{}
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Stop() })
	ctx := context.Background()

	out := render(t, Options{Cluster: "dev", Zone: "sbx.example.com", Admins: []string{"tmeaney"}})
	d := dynamic.NewForConfigOrDie(cfg)
	applyKinds(t, d, out, "ValidatingAdmissionPolicy", "ValidatingAdmissionPolicyBinding")

	sso := "arn:aws:sts::1:assumed-role/AWSReservedSSO_Admin_abc/"
	as := func(user string) kubernetes.Interface {
		c := rest.CopyConfig(cfg)
		c.Impersonate = rest.ImpersonationConfig{UserName: user, Groups: []string{"system:masters"}}
		// As EKS presents an SSO identity: @ is - in the username, and the
		// raw session name is in extra.
		if strings.HasPrefix(user, "arn:") {
			c.Impersonate.UserName = strings.ReplaceAll(user, "@", "-")
			c.Impersonate.Extra = map[string][]string{"sessionName": {user[strings.LastIndex(user, "/")+1:]}}
		}
		return kubernetes.NewForConfigOrDie(c)
	}
	alice, bob, admin := as(sso+"alice@example.com"), as(sso+"bob@example.com"), as(sso+"tmeaney@example.com")
	reaper := as("system:serviceaccount:k8scmdr-system:k8scmdr-reaper")
	// An app's hub: a service account in the sandbox, which creates the
	// extra namespaces the sandbox owns.
	hub := as("system:serviceaccount:sbx-a:hub")
	owned := func(name, owner string) *corev1.Namespace {
		return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"k8scmdr.dev/owner": owner, "k8scmdr.dev/sandbox": "a"}}}
	}
	ns := func(name, owner string) *corev1.Namespace {
		return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"k8scmdr.dev/owner": owner}}}
	}
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "x"}}

	// The policy takes a moment to load after it is created.
	deadline := time.Now().Add(30 * time.Second)
	for {
		_, err := bob.CoreV1().Namespaces().Create(ctx, ns("sbx-probe", "alice"), metav1.CreateOptions{})
		if err != nil {
			break
		}
		_ = admin.CoreV1().Namespaces().Delete(ctx, "sbx-probe", metav1.DeleteOptions{})
		if time.Now().After(deadline) {
			t.Fatal("the policy never took effect")
		}
		time.Sleep(time.Second)
	}

	for _, c := range []struct {
		name string
		do   func() error
		ok   bool
	}{
		{"alice creates her sandbox", func() error {
			_, err := alice.CoreV1().Namespaces().Create(ctx, ns("sbx-a", "alice"), metav1.CreateOptions{})
			return err
		}, true},
		{"bob cannot create a sandbox in alice's name", func() error {
			_, err := bob.CoreV1().Namespaces().Create(ctx, ns("sbx-forged", "alice"), metav1.CreateOptions{})
			return err
		}, false},
		{"alice deploys into hers", func() error {
			_, err := alice.CoreV1().ConfigMaps("sbx-a").Create(ctx, cm, metav1.CreateOptions{})
			return err
		}, true},
		{"bob cannot deploy into alice's", func() error {
			c := cm.DeepCopy()
			c.Name = "y"
			_, err := bob.CoreV1().ConfigMaps("sbx-a").Create(ctx, c, metav1.CreateOptions{})
			return err
		}, false},
		{"bob cannot delete in alice's", func() error {
			return bob.CoreV1().ConfigMaps("sbx-a").Delete(ctx, "x", metav1.DeleteOptions{})
		}, false},
		{"bob cannot take alice's sandbox by relabelling it", func() error {
			_, err := bob.CoreV1().Namespaces().Patch(ctx, "sbx-a", types.MergePatchType, []byte(`{"metadata":{"labels":{"k8scmdr.dev/owner":"bob"}}}`), metav1.PatchOptions{})
			return err
		}, false},
		{"bob cannot delete alice's sandbox", func() error {
			return bob.CoreV1().Namespaces().Delete(ctx, "sbx-a", metav1.DeleteOptions{})
		}, false},
		{"bob can still touch namespaces without an owner", func() error {
			_, err := bob.CoreV1().ConfigMaps("default").Create(ctx, cm, metav1.CreateOptions{})
			return err
		}, true},
		// Cluster-scoped objects are in no sandbox. A namespaceSelector never
		// skips them, so the policy must leave them alone itself: `cluster up`
		// installs the reaper's ClusterRole as a person, not a system: user.
		{"bob can create a ClusterRole", func() error {
			_, err := bob.RbacV1().ClusterRoles().Create(ctx, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "x"}}, metav1.CreateOptions{})
			return err
		}, true},
		{"bob can delete a ClusterRole", func() error {
			return bob.RbacV1().ClusterRoles().Delete(ctx, "x", metav1.DeleteOptions{})
		}, true},
		// Namespaces a sandbox owns beyond its own: labelled for the sandbox
		// and its owner, they are protected like the sandbox's own.
		{"the app's hub creates a namespace for alice's sandbox", func() error {
			_, err := hub.CoreV1().Namespaces().Create(ctx, owned("app-x", "alice"), metav1.CreateOptions{})
			return err
		}, true},
		{"alice deploys into an owned namespace", func() error {
			_, err := alice.CoreV1().ConfigMaps("app-x").Create(ctx, cm, metav1.CreateOptions{})
			return err
		}, true},
		{"the hub deploys into an owned namespace", func() error {
			c := cm.DeepCopy()
			c.Name = "hub"
			_, err := hub.CoreV1().ConfigMaps("app-x").Create(ctx, c, metav1.CreateOptions{})
			return err
		}, true},
		{"bob cannot deploy into an owned namespace", func() error {
			c := cm.DeepCopy()
			c.Name = "y"
			_, err := bob.CoreV1().ConfigMaps("app-x").Create(ctx, c, metav1.CreateOptions{})
			return err
		}, false},
		{"bob cannot take an owned namespace by relabelling it", func() error {
			_, err := bob.CoreV1().Namespaces().Patch(ctx, "app-x", types.MergePatchType, []byte(`{"metadata":{"labels":{"k8scmdr.dev/owner":"bob"}}}`), metav1.PatchOptions{})
			return err
		}, false},
		{"bob cannot delete an owned namespace", func() error {
			return bob.CoreV1().Namespaces().Delete(ctx, "app-x", metav1.DeleteOptions{})
		}, false},
		{"bob cannot make an owned namespace in alice's name", func() error {
			_, err := bob.CoreV1().Namespaces().Create(ctx, owned("app-forged", "alice"), metav1.CreateOptions{})
			return err
		}, false},
		// Cluster-scoped objects are in no namespace, so the policy does not
		// cover them, labelled or not: Helm's ownership check is what keeps
		// one sandbox's from another's.
		{"bob can create a ClusterRole labelled for alice's sandbox", func() error {
			_, err := bob.RbacV1().ClusterRoles().Create(ctx, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "labelled", Labels: map[string]string{"k8scmdr.dev/sandbox": "a", "k8scmdr.dev/owner": "alice"}}}, metav1.CreateOptions{})
			return err
		}, true},
		{"the reaper can delete an owned namespace", func() error {
			return reaper.CoreV1().Namespaces().Delete(ctx, "app-x", metav1.DeleteOptions{})
		}, true},
		{"the reaper can delete in alice's", func() error {
			return reaper.CoreV1().ConfigMaps("sbx-a").Delete(ctx, "x", metav1.DeleteOptions{})
		}, true},
		{"an admin can delete alice's sandbox", func() error {
			return admin.CoreV1().Namespaces().Delete(ctx, "sbx-a", metav1.DeleteOptions{})
		}, true},
	} {
		err := c.do()
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v", c.name, err)
		}
		if err != nil && !c.ok && !strings.Contains(err.Error(), "belongs to alice") {
			t.Errorf("%s: refused, but not by the policy: %v", c.name, err)
		}
	}
}

// applyKinds creates the objects of the given kinds from a rendered chart.
func applyKinds(t *testing.T, d dynamic.Interface, manifest string, kinds ...string) {
	t.Helper()
	dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader([]byte(manifest)), 4096)
	for {
		var u unstructured.Unstructured
		if err := dec.Decode(&u.Object); err != nil {
			if errors.Is(err, io.EOF) {
				return
			}
			t.Fatal(err)
		}
		if u.Object == nil || !contains(kinds, u.GetKind()) {
			continue
		}
		gvr := schema.GroupVersionResource{Group: "admissionregistration.k8s.io", Version: "v1", Resource: strings.ToLower(u.GetKind()) + "s"}
		if u.GetKind() == "ValidatingAdmissionPolicy" {
			gvr.Resource = "validatingadmissionpolicies"
		}
		if _, err := d.Resource(gvr).Create(context.Background(), &u, metav1.CreateOptions{}); err != nil {
			t.Fatalf("%s %s: %v", u.GetKind(), u.GetName(), err)
		}
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

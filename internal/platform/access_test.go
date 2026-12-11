package platform

import (
	"bytes"
	"context"
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

func TestGrantNamespaced(t *testing.T) {
	ctx := context.Background()
	k := fake.NewClientset(ns("apps"))
	var log bytes.Buffer
	ids := []v1alpha1.NamespacedAccess{{Name: "hub", Namespaces: []string{"apps", "apps-db"}}}
	if err := grantNamespaced(ctx, k, ids, &log); err != nil {
		t.Fatal(err)
	}
	// The missing namespace is created; both are bound.
	if _, err := k.CoreV1().Namespaces().Get(ctx, "apps-db", metav1.GetOptions{}); err != nil {
		t.Fatalf("apps-db not created: %v", err)
	}
	if !strings.Contains(log.String(), "created namespace apps-db for access hub") {
		t.Errorf("log = %q", log.String())
	}
	for _, n := range []string{"apps", "apps-db"} {
		b, err := k.RbacV1().RoleBindings(n).Get(ctx, "k8scmdr-access-hub", metav1.GetOptions{})
		if err != nil {
			t.Fatalf("%s: %v", n, err)
		}
		if b.RoleRef.Name != accessRole || len(b.Subjects) != 1 || b.Subjects[0].Kind != rbacv1.UserKind || b.Subjects[0].Name != "k8scmdr:access:hub" {
			t.Errorf("%s binding = %+v", n, b)
		}
	}
	// Running again changes nothing.
	if err := grantNamespaced(ctx, k, ids, &log); err != nil {
		t.Fatal(err)
	}
	// Dropping a namespace removes only its binding; the namespace stays.
	log.Reset()
	ids[0].Namespaces = []string{"apps"}
	if err := grantNamespaced(ctx, k, ids, &log); err != nil {
		t.Fatal(err)
	}
	if _, err := k.RbacV1().RoleBindings("apps-db").Get(ctx, "k8scmdr-access-hub", metav1.GetOptions{}); err == nil {
		t.Error("apps-db binding kept")
	}
	if _, err := k.CoreV1().Namespaces().Get(ctx, "apps-db", metav1.GetOptions{}); err != nil {
		t.Error("apps-db namespace deleted")
	}
	if _, err := k.RbacV1().RoleBindings("apps").Get(ctx, "k8scmdr-access-hub", metav1.GetOptions{}); err != nil {
		t.Error("apps binding removed")
	}
	if !strings.Contains(log.String(), "hub no longer has access to apps-db") {
		t.Errorf("log = %q", log.String())
	}
	// No identities: every binding k8scmdr made goes.
	if err := grantNamespaced(ctx, k, nil, &log); err != nil {
		t.Fatal(err)
	}
	if l, _ := k.RbacV1().RoleBindings("").List(ctx, metav1.ListOptions{}); len(l.Items) != 0 {
		t.Errorf("bindings left: %v", l.Items)
	}
}

func TestGrantNamespacedLeavesForeignBindings(t *testing.T) {
	ctx := context.Background()
	mine := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Namespace: "apps", Name: "k8scmdr-access-hub"},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "cluster-admin"},
	}
	k := fake.NewClientset(ns("apps"), mine)
	err := grantNamespaced(ctx, k, []v1alpha1.NamespacedAccess{{Name: "hub", Namespaces: []string{"apps"}}}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "k8scmdr did not make it") {
		t.Fatalf("err = %v", err)
	}
	if b, _ := k.RbacV1().RoleBindings("apps").Get(ctx, "k8scmdr-access-hub", metav1.GetOptions{}); b.RoleRef.Name != "cluster-admin" {
		t.Error("a binding k8scmdr did not make was changed")
	}
}

func TestGrantNamespacedReplacesAStaleRoleRef(t *testing.T) {
	ctx := context.Background()
	old := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Namespace: "apps", Name: "k8scmdr-access-hub", Labels: map[string]string{accessLabel: "hub"}},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "edit"},
	}
	k := fake.NewClientset(ns("apps"), old)
	if err := grantNamespaced(ctx, k, []v1alpha1.NamespacedAccess{{Name: "hub", Namespaces: []string{"apps"}}}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if b, _ := k.RbacV1().RoleBindings("apps").Get(ctx, "k8scmdr-access-hub", metav1.GetOptions{}); b.RoleRef.Name != accessRole {
		t.Errorf("roleRef = %s", b.RoleRef.Name)
	}
}

func TestGrantNamespacedRefusesASandbox(t *testing.T) {
	ctx := context.Background()
	sbx := ns("sbx-alice-shop")
	sbx.Labels = map[string]string{sandboxOwnerLabel: "alice"}
	k := fake.NewClientset(sbx)
	err := grantNamespaced(ctx, k, []v1alpha1.NamespacedAccess{{Name: "hub", Namespaces: []string{"new", "sbx-alice-shop"}}}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "is alice's sandbox") {
		t.Fatalf("err = %v", err)
	}
	// Nothing is created before the refusal.
	if _, err := k.CoreV1().Namespaces().Get(ctx, "new", metav1.GetOptions{}); err == nil {
		t.Error("created a namespace before refusing")
	}
}

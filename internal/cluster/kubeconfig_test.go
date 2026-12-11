package cluster

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/client-go/tools/clientcmd"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

func TestNamespacedKubeconfig(t *testing.T) {
	ctx := context.Background()
	m, _, store := newManager(t, "203.0.113.7")
	c := eksCluster()
	c.Status.APIServer, c.Status.CertificateAuthority = "https://abc.eks.amazonaws.com", "Y2E="
	if err := store.Put(ctx, c); err != nil {
		t.Fatal(err)
	}
	if _, err := m.NamespacedKubeconfig(ctx, "dev", "hub"); err == nil || !strings.Contains(err.Error(), "no spec.access.namespaced identities") {
		t.Fatalf("no identities: %v", err)
	}
	c.Spec.Access = &v1alpha1.AccessSpec{Namespaced: []v1alpha1.NamespacedAccess{{Name: "hub", Namespaces: []string{"apps", "apps-db"}}, {Name: "ci", Namespaces: []string{"ci"}}}}
	if err := store.Put(ctx, c); err != nil {
		t.Fatal(err)
	}
	if _, err := m.NamespacedKubeconfig(ctx, "dev", "nope"); err == nil || !strings.Contains(err.Error(), "it has hub, ci") {
		t.Fatalf("unknown identity: %v", err)
	}
	p, err := m.NamespacedKubeconfig(ctx, "dev", "hub")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(p) != "dev.as-hub.yaml" {
		t.Errorf("path = %s", p)
	}
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("stat: %v %v", fi, err)
	}
	cfg, err := clientcmd.LoadFromFile(p)
	if err != nil {
		t.Fatal(err)
	}
	ctxt := cfg.Contexts[cfg.CurrentContext]
	u := cfg.AuthInfos[ctxt.AuthInfo]
	if u.Impersonate != "k8scmdr:access:hub" || len(u.ImpersonateGroups) != 1 || u.ImpersonateGroups[0] != "k8scmdr:access" {
		t.Errorf("impersonates %q %v", u.Impersonate, u.ImpersonateGroups)
	}
	if ctxt.Namespace != "apps" {
		t.Errorf("namespace = %q", ctxt.Namespace)
	}
	if u.Exec == nil || u.Exec.Command != "aws" {
		t.Errorf("credentials not kept: %+v", u.Exec)
	}
	// The admin kubeconfig is untouched.
	admin, _ := clientcmd.LoadFromFile(m.KubeconfigPath("dev"))
	for _, a := range admin.AuthInfos {
		if a.Impersonate != "" {
			t.Error("admin kubeconfig impersonates")
		}
	}
}

// An access block with only namespaced identities still gives Terraform a
// list of roles, not null.
func TestAccessRolesNeverNull(t *testing.T) {
	c := eksCluster()
	c.Spec.Access = &v1alpha1.AccessSpec{Namespaced: []v1alpha1.NamespacedAccess{{Name: "hub", Namespaces: []string{"apps"}}}}
	if r := accessRoles(c); r == nil {
		t.Fatal("access_roles is nil")
	}
}

// A machine that takes its kubeconfig from the record, such as an invited
// colleague's, learns the public endpoint is closed, so with the tunnel
// down k8scmdr says so instead of timing out.
func TestKubeconfigFromRecordKnowsTheEndpointIsClosed(t *testing.T) {
	ctx := context.Background()
	m, _, store := newManager(t, "203.0.113.7")
	m.KubeconfigDir = filepath.Join(m.KubeconfigDir, "new") // a machine with no k8scmdr directory yet
	c := eksCluster()
	c.Status.APIServer, c.Status.CertificateAuthority = "https://abc.eks.amazonaws.com", "Y2E="
	c.Annotations = map[string]string{AnnotationPublicAPI: "closed"}
	if err := store.Put(ctx, c); err != nil {
		t.Fatal(err)
	}
	if m.kubeconfigs().PublicClosed("dev") {
		t.Fatal("closed before the kubeconfig was written")
	}
	if _, err := m.Kubeconfig(ctx, "dev"); err != nil {
		t.Fatal(err)
	}
	if !m.kubeconfigs().PublicClosed("dev") {
		t.Error("the record says closed, but this machine does not know")
	}
	if _, err := m.kubeconfigs().Path("dev"); err == nil || !strings.Contains(err.Error(), "public API endpoint is closed") {
		t.Errorf("Path with the tunnel down: %v", err)
	}
}

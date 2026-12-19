package core

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/platform"
)

func cluster(core map[string]v1alpha1.ClusterCore) *v1alpha1.Cluster {
	return &v1alpha1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "dev"},
		Spec:       v1alpha1.ClusterSpec{DNS: v1alpha1.DNSSpec{Zone: "sbx.example.com"}, Core: core},
	}
}

func TestEnabledOrdersByProviderAndHonoursAliases(t *testing.T) {
	got, err := enabled(cluster(map[string]v1alpha1.ClusterCore{
		"auth":     {Provider: "dex"},
		"nats":     {},
		"postgres": {},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "postgres,nats,dex" {
		t.Fatalf("order = %v", got)
	}
}

func TestEnabledRejectsUnknownAndDuplicateProviders(t *testing.T) {
	if _, err := enabled(cluster(map[string]v1alpha1.ClusterCore{"auth": {}})); err == nil || !strings.Contains(err.Error(), `no core provider "auth"`) {
		t.Fatalf("unknown provider: %v", err)
	}
	if _, err := enabled(cluster(map[string]v1alpha1.ClusterCore{"db": {Provider: "postgres"}, "postgres": {}})); err == nil {
		t.Fatal("want an error for two keys on one provider")
	}
}

func TestValidateName(t *testing.T) {
	for _, ok := range []string{"t1", "pr-1234", "a"} {
		if err := ValidateName(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "1t", "T1", "t_1", "t-", strings.Repeat("a", 21)} {
		if ValidateName(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestRecordFor(t *testing.T) {
	r := Record{"postgres.url": "u", "postgres.user": "x", "nats.url": "n"}
	got := r.For("postgres")
	if len(got) != 2 || got["url"] != "u" {
		t.Fatalf("got %v", got)
	}
	if len(Record(nil).For("nats")) != 0 {
		t.Fatal("nil record")
	}
}

func TestAccountsConf(t *testing.T) {
	out := accountsConf(map[string]account{
		"T_PR_1":     {User: "t_pr_1", Password: "p\"w", MaxFile: "1G", MaxMem: "64M"},
		adminAccount: {User: "k8scmdr", Password: "a"},
	})
	for _, want := range []string{
		"accounts: {",
		"K8SCMDR: {\n    jetstream: enabled",
		"T_PR_1: {\n    jetstream: { max_file: 1G, max_mem: 64M }",
		`users: [ { user: "t_pr_1", password: "p\"w" } ]`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Index(out, "K8SCMDR") > strings.Index(out, "T_PR_1") {
		t.Error("accounts not sorted")
	}
}

func TestPostgresChartRenders(t *testing.T) {
	size := resource.MustParse("30Gi")
	cs := postgres{}.Components(nil, v1alpha1.ClusterCore{Storage: &size})
	out, err := platform.Render(cs[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"kind: StatefulSet", "pgvector/pgvector:0.8.7-pg17-trixie", "storage: 30Gi", "helm.sh/resource-policy: keep"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestNATSMountsAccountsForServerAndReloader(t *testing.T) {
	v := natsProvider{}.Components(nil, v1alpha1.ClusterCore{})[0].Values
	inc := v["config"].(map[string]any)["merge"].(map[string]any)["zz$include"]
	if inc != "../nats-accounts/accounts.conf" {
		t.Fatalf("include = %v", inc)
	}
	if v["container"].(map[string]any)["patch"] == nil {
		t.Error("the server does not mount the accounts")
	}
	// The chart copies /etc/ mounts into the reloader; patching it too
	// makes duplicate mounts the API server rejects.
	if _, ok := v["reloader"]; ok {
		t.Error("reloader must not be patched")
	}
}

func TestIdent(t *testing.T) {
	if got := ident("t_", "pr-12"); got != "t_pr_12" {
		t.Fatal(got)
	}
	if got := quote("a'b"); got != "'a''b'" {
		t.Fatal(got)
	}
}

func TestRemovedAndRefuseIfTenants(t *testing.T) {
	prev := cluster(map[string]v1alpha1.ClusterCore{"postgres": {}, "auth": {Provider: "dex"}, "nats": {}})
	next := cluster(map[string]v1alpha1.ClusterCore{"db": {Provider: "postgres"}})
	gone, err := Removed(prev, next)
	if err != nil || strings.Join(gone, ",") != "nats,dex" {
		t.Fatalf("Removed = %v, %v; want nats,dex", gone, err)
	}
	tenant := func(name string, keys ...string) *corev1.Secret {
		s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: recordName(name), Namespace: Namespace, Labels: map[string]string{TenantLabel: name}}, Data: map[string][]byte{}}
		for _, k := range keys {
			s.Data[k] = []byte("x")
		}
		return s
	}
	k := fake.NewClientset(tenant("pr-2", "postgres.url", "dex.clientID"), tenant("pr-1", "dex.clientID"), tenant("pr-3", "postgres.url"))
	err = RefuseIfTenants(context.Background(), k, gone)
	if err == nil || !strings.Contains(err.Error(), "dex by pr-1, pr-2") || strings.Contains(err.Error(), "nats") || strings.Contains(err.Error(), "pr-3") {
		t.Fatalf("err = %v, want only dex's tenants pr-1 and pr-2 named", err)
	}
	if err := RefuseIfTenants(context.Background(), k, []string{"nats"}); err != nil {
		t.Fatalf("nats has no tenants: %v", err)
	}
}

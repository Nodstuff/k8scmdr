package core

import (
	"context"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

// TestTenantE2E creates a tenant on a real cluster's core, uses it as the
// tenant would, and checks delete leaves nothing. Set
// K8SCMDR_E2E_CORE_KUBECONFIG and K8SCMDR_E2E_CORE_DOMAIN (<cluster>.<zone>)
// for a cluster bootstrapped with postgres, nats and dex.
func TestTenantE2E(t *testing.T) {
	kc, domain := os.Getenv("K8SCMDR_E2E_CORE_KUBECONFIG"), os.Getenv("K8SCMDR_E2E_CORE_DOMAIN")
	if kc == "" || domain == "" {
		t.Skip("set K8SCMDR_E2E_CORE_KUBECONFIG and K8SCMDR_E2E_CORE_DOMAIN")
	}
	name, zone, _ := strings.Cut(domain, ".")
	c := &v1alpha1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: v1alpha1.ClusterSpec{DNS: v1alpha1.DNSSpec{Zone: zone}, Core: map[string]v1alpha1.ClusterCore{
			"postgres": {}, "nats": {}, "auth": {Provider: "dex"},
		}},
	}
	e, err := NewEnv(c, kc, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	tn := fmt.Sprintf("e2e-%d", time.Now().Unix()%100000)
	rec, err := CreateTenant(ctx, e, Tenant{Name: tn, Extensions: []string{"vector"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = DeleteTenant(context.Background(), e, tn) })

	// Again: same passwords.
	again, err := CreateTenant(ctx, e, Tenant{Name: tn, Extensions: []string{"vector"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"postgres.password", "nats.password", "dex.clientSecret"} {
		if rec[k] == "" || again[k] != rec[k] {
			t.Errorf("%s changed or empty on re-create", k)
		}
	}

	pg := rec.For("postgres")
	tenantConn := func() (*pgx.Conn, error) {
		cfg, err := pgx.ParseConfig(strings.Replace(pg["url"], pg["host"], "pg", 1))
		if err != nil {
			return nil, err
		}
		fwd := e.Forward(postgresRelease, 5432)
		cfg.DialFunc = func(ctx context.Context, _, _ string) (net.Conn, error) { return fwd.Dial(ctx) }
		cfg.LookupFunc = func(context.Context, string) ([]string, error) { return []string{"forwarded"}, nil }
		return pgx.ConnectConfig(ctx, cfg)
	}
	conn, err := tenantConn()
	if err != nil {
		t.Fatal(err)
	}
	var v string
	if err := conn.QueryRow(ctx, "SELECT '[1,2,3]'::vector::text").Scan(&v); err != nil || v != "[1,2,3]" {
		t.Fatalf("vector as tenant: %q %v", v, err)
	}
	conn.Close(ctx)

	n := rec.For("nats")
	nc, err := natsProvider{}.connect(e, n["user"], n["password"])
	if err != nil {
		t.Fatal(err)
	}
	js, _ := jetstream.New(nc)
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: "E2E", Subjects: []string{"e2e.>"}}); err != nil {
		t.Fatal(err)
	}
	nc.Close()

	if err := DeleteTenant(ctx, e, tn); err != nil {
		t.Fatal(err)
	}
	if _, err := tenantConn(); err == nil {
		t.Error("tenant can still log in to Postgres after delete")
	}
	if _, err := GetTenant(ctx, e, tn); err == nil {
		t.Error("record survived delete")
	}
	names, _ := ListTenants(ctx, e)
	for _, got := range names {
		if got == tn {
			t.Error("tenant still listed")
		}
	}
}

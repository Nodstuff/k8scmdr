package core

import (
	"testing"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/platform/netpoltest"
)

func TestNetworkPolicy(t *testing.T) {
	c := &v1alpha1.Cluster{}
	c.Spec.Access = &v1alpha1.AccessSpec{Namespaced: []v1alpha1.NamespacedAccess{{Name: "hub", Namespaces: []string{"hub", "hub-jobs"}}}}
	c.Spec.CoreClients = []string{"billing", "hub"}
	np := networkPolicy(c)

	pod := func(ns string, kv ...string) netpoltest.Source {
		s := netpoltest.Source{Namespace: ns, PodLabels: map[string]string{}}
		for i := 0; i < len(kv); i += 2 {
			s.PodLabels[kv[i]] = kv[i+1]
		}
		return s
	}
	var (
		self     = pod(Namespace)
		reaper   = pod("k8scmdr-system", "app.kubernetes.io/name", "k8scmdr-reaper")
		fakeReap = pod("sbx-a", "app.kubernetes.io/name", "k8scmdr-reaper")
		zot      = pod("k8scmdr-system", "app.kubernetes.io/name", "zot")
		vpn      = pod("k8scmdr-system", "app.kubernetes.io/name", "k8scmdr-vpn")
		portus   = pod("k8scmdr-system", "app.kubernetes.io/managed-by", "portus-gateway", "app.kubernetes.io/component", "dataplane")
		envoy    = pod("envoy-gateway-system")
		sandbox  = netpoltest.Source{Namespace: "sbx-a", NamespaceLabels: map[string]string{sandboxLabel: "a"}}
		owned    = netpoltest.Source{Namespace: "a-jobs", NamespaceLabels: map[string]string{sandboxLabel: "a"}}
		access   = pod("hub-jobs")
		client   = pod("billing")
		other    = pod("default")
	)
	for _, tc := range []struct {
		name string
		src  netpoltest.Source
		port int
		want bool
	}{
		{"the core itself", self, dexGRPCPort, true},
		{"the reaper, to Dex's admin API", reaper, dexGRPCPort, true},
		{"the reaper, to Postgres", reaper, postgresPort, true},
		{"the reaper, to NATS", reaper, natsPort, true},
		{"the reaper's labels elsewhere", fakeReap, dexGRPCPort, false},
		{"another pod in the reaper's namespace", zot, dexGRPCPort, false},
		{"a sandbox, to Dex's admin API", sandbox, dexGRPCPort, false},
		{"a sandbox, to Postgres", sandbox, postgresPort, true},
		{"a sandbox, to NATS", sandbox, natsPort, true},
		{"a namespace a sandbox owns, to Postgres", owned, postgresPort, true},
		{"a sandbox, to Dex's issuer directly", sandbox, dexHTTPPort, false},
		{"Portus's data plane, to Dex's issuer", portus, dexHTTPPort, true},
		{"Portus's data plane, to Dex's admin API", portus, dexGRPCPort, false},
		{"Envoy's proxy, to Dex's issuer", envoy, dexHTTPPort, true},
		{"a namespaced identity's namespace, to Postgres", access, postgresPort, true},
		{"a namespaced identity's namespace, to Dex's admin API", access, dexGRPCPort, false},
		{"a core client's namespace, to Postgres", client, postgresPort, true},
		{"a core client's namespace, to NATS", client, natsPort, true},
		{"a core client's namespace, to Dex's admin API", client, dexGRPCPort, false},
		{"the VPN, to Postgres", vpn, postgresPort, true},
		{"the VPN, to Dex's admin API", vpn, dexGRPCPort, false},
		{"any other namespace, to Postgres", other, postgresPort, false},
	} {
		if got := netpoltest.Admits(np, Namespace, tc.src, tc.port); got != tc.want {
			t.Errorf("%s (port %d): admitted = %v, want %v", tc.name, tc.port, got, tc.want)
		}
	}
	if len(np.Spec.PodSelector.MatchLabels)+len(np.Spec.PodSelector.MatchExpressions) != 0 {
		t.Errorf("the policy must select every pod in the core, not %v", np.Spec.PodSelector)
	}
}

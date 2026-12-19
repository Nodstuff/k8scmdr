package sandbox

import (
	"testing"

	"github.com/Nodstuff/k8scmdr/internal/platform/netpoltest"
)

func TestIsolation(t *testing.T) {
	np := isolation("a")
	labelled := func(ns, sandbox string) netpoltest.Source {
		return netpoltest.Source{Namespace: ns, NamespaceLabels: map[string]string{LabelSandbox: sandbox}}
	}
	pod := func(ns string, kv ...string) netpoltest.Source {
		s := netpoltest.Source{Namespace: ns, PodLabels: map[string]string{}}
		for i := 0; i < len(kv); i += 2 {
			s.PodLabels[kv[i]] = kv[i+1]
		}
		return s
	}
	dataplane := []string{"app.kubernetes.io/managed-by", "portus-gateway", "app.kubernetes.io/component", "dataplane"}
	for _, tc := range []struct {
		name string
		src  netpoltest.Source
		want bool
	}{
		{"its own namespace", labelled("sbx-a", "a"), true},
		{"a namespace it owns", labelled("a-jobs", "a"), true},
		{"another sandbox", labelled("sbx-b", "b"), false},
		{"another sandbox's pod with the data plane's labels", func() netpoltest.Source {
			s := pod("sbx-b", dataplane...)
			s.NamespaceLabels = map[string]string{LabelSandbox: "b"}
			return s
		}(), false},
		{"Portus's data plane", pod("k8scmdr-system", dataplane...), true},
		{"Portus's own pods", pod("portus-system"), true},
		{"Envoy's proxy", pod("envoy-gateway-system", "app.kubernetes.io/component", "proxy"), true},
		{"the VPN", pod("k8scmdr-system", "app.kubernetes.io/name", "k8scmdr-vpn"), true},
		{"the reaper", pod("k8scmdr-system", "app.kubernetes.io/name", "k8scmdr-reaper"), false},
		{"the core", pod("k8scmdr-core"), false},
		{"a namespaced identity's app", pod("hub"), false},
	} {
		if got := netpoltest.Admits(np, "sbx-a", tc.src, 8080); got != tc.want {
			t.Errorf("%s: admitted = %v, want %v", tc.name, got, tc.want)
		}
	}
	if len(np.Spec.PodSelector.MatchLabels)+len(np.Spec.PodSelector.MatchExpressions) != 0 {
		t.Errorf("the policy must select every pod in the namespace, not %v", np.Spec.PodSelector)
	}
}

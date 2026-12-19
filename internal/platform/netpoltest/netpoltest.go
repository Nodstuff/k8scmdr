// Package netpoltest evaluates NetworkPolicies the way the API defines
// them, so tests can state who a policy admits rather than how it is
// spelled.
package netpoltest

import (
	"maps"

	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

// Source is a pod that opens a connection.
type Source struct {
	Namespace string
	// NamespaceLabels are its namespace's labels besides
	// kubernetes.io/metadata.name, which every namespace carries.
	NamespaceLabels map[string]string
	PodLabels       map[string]string
}

// Admits says whether np, in namespace ns, admits TCP from src to port of
// the pods it selects. It handles the selectors and ports k8scmdr writes;
// an ipBlock never matches.
func Admits(np *networkingv1.NetworkPolicy, ns string, src Source, port int) bool {
	nsLabels := labels.Set{"kubernetes.io/metadata.name": src.Namespace}
	maps.Copy(nsLabels, src.NamespaceLabels)
	for _, r := range np.Spec.Ingress {
		if !portMatches(r.Ports, port) {
			continue
		}
		if len(r.From) == 0 {
			return true
		}
		for _, p := range r.From {
			if p.IPBlock != nil {
				continue
			}
			nsOK := src.Namespace == ns
			if p.NamespaceSelector != nil {
				nsOK = matches(p.NamespaceSelector, nsLabels)
			}
			if nsOK && (p.PodSelector == nil || matches(p.PodSelector, labels.Set(src.PodLabels))) {
				return true
			}
		}
	}
	return false
}

func portMatches(ports []networkingv1.NetworkPolicyPort, port int) bool {
	if len(ports) == 0 {
		return true
	}
	for _, p := range ports {
		if p.Port == nil || p.Port.IntValue() == port {
			return true
		}
	}
	return false
}

func matches(s *metav1.LabelSelector, l labels.Set) bool {
	sel, err := metav1.LabelSelectorAsSelector(s)
	return err == nil && sel.Matches(l)
}

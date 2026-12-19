package sandbox

import (
	"context"
	"fmt"

	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Nodstuff/k8scmdr/internal/platform"
	"github.com/Nodstuff/k8scmdr/internal/project"
)

// isolationPolicy is the NetworkPolicy in each of a sandbox's namespaces.
const isolationPolicy = "k8scmdr-sandbox"

// isolation admits to a namespace of sandbox name only the sandbox's own
// namespaces, the gateway, the VPN (full peers reach Services through
// it) and, to its status port, the CloudNativePG operator. Other sandboxes and other pods reach it through the gateway, by its
// hostnames. Policies add up, so a sandbox that must admit more, such as
// an admission webhook the API server calls, adds its own.
func isolation(name string) *networkingv1.NetworkPolicy {
	from := []networkingv1.NetworkPolicyPeer{{NamespaceSelector: &metav1.LabelSelector{
		MatchLabels: map[string]string{LabelSandbox: name},
	}}}
	from = append(from, platform.FromGateways()...)
	from = append(from, platform.FromVPN())
	return &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: isolationPolicy},
		Spec: networkingv1.NetworkPolicySpec{
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
			Ingress:     []networkingv1.NetworkPolicyIngressRule{{From: from}, platform.FromCloudNativePG()},
		},
	}
}

// isolateOwned isolates the namespaces sandbox name's release made that
// `down` would delete with it; the ones it leaves are not the sandbox's.
func isolateOwned(ctx context.Context, e *Env, name string) error {
	own, err := e.Core.Kube.CoreV1().Namespaces().Get(ctx, project.Namespace(name), metav1.GetOptions{})
	if err != nil {
		return err
	}
	sel, _, err := owned(ctx, e, name, own)
	if err != nil {
		return err
	}
	for _, o := range sel {
		if o.Keep != "" || o.Terminating {
			continue
		}
		if err := platform.ApplyNetworkPolicy(ctx, e.Core.Kube, o.Name, isolation(name)); err != nil {
			return fmt.Errorf("isolating namespace %s: %w", o.Name, err)
		}
	}
	return nil
}

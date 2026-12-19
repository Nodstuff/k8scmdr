package core

import (
	"slices"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/platform"
)

// The core's container ports.
const (
	dexHTTPPort  = 5556
	dexGRPCPort  = 5557
	postgresPort = 5432
	natsPort     = 4222
)

// sandboxLabel is project.LabelSandbox, which every sandbox's namespaces
// carry (project imports this package, so it cannot be used here).
const sandboxLabel = "k8scmdr.dev/sandbox"

// networkPolicy admits to the core only:
//   - the core itself;
//   - the reaper, which deletes tenants on every service, Dex's gRPC API
//     included. That API has no authentication, so nothing else reaches
//     it; k8scmdr comes in through a port-forward, which NetworkPolicy does
//     not filter;
//   - the gateway, to Dex's issuer;
//   - to Postgres and NATS, the namespaces whose apps hold tenant
//     credentials (sandboxes', spec.access.namespaced's and
//     spec.coreClients) and the VPN, through which full peers reach
//     Services.
func networkPolicy(c *v1alpha1.Cluster) *networkingv1.NetworkPolicy {
	clients := []networkingv1.NetworkPolicyPeer{
		{NamespaceSelector: &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
			{Key: sandboxLabel, Operator: metav1.LabelSelectorOpExists},
		}}},
		platform.FromVPN(),
	}
	access := slices.Clone(c.Spec.CoreClients)
	if c.Spec.Access != nil {
		for _, id := range c.Spec.Access.Namespaced {
			access = append(access, id.Namespaces...)
		}
	}
	slices.Sort(access)
	for _, ns := range slices.Compact(access) {
		clients = append(clients, networkingv1.NetworkPolicyPeer{NamespaceSelector: &metav1.LabelSelector{
			MatchLabels: map[string]string{"kubernetes.io/metadata.name": ns},
		}})
	}
	return &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "k8scmdr-core"},
		Spec: networkingv1.NetworkPolicySpec{
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
			Ingress: []networkingv1.NetworkPolicyIngressRule{
				{From: []networkingv1.NetworkPolicyPeer{{PodSelector: &metav1.LabelSelector{}}}},
				{From: []networkingv1.NetworkPolicyPeer{platform.FromReaper()}, Ports: ports(postgresPort, natsPort, dexGRPCPort)},
				{From: platform.FromGateways(), Ports: ports(dexHTTPPort)},
				{From: clients, Ports: ports(postgresPort, natsPort)},
			},
		},
	}
}

func ports(ps ...int) []networkingv1.NetworkPolicyPort {
	tcp := corev1.ProtocolTCP
	out := make([]networkingv1.NetworkPolicyPort, len(ps))
	for i, p := range ps {
		port := intstr.FromInt(p)
		out[i] = networkingv1.NetworkPolicyPort{Protocol: &tcp, Port: &port}
	}
	return out
}

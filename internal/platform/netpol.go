package platform

import (
	"context"
	"fmt"
	"maps"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"
)

// The pods k8scmdr's NetworkPolicies admit. The VPC CNI's policy agent
// always admits the node's own address, so the kubelet's probes need no
// rule; a port-forward enters the pod's network namespace and is not
// filtered at all.

// FromGateways are the pods that carry the gateway's traffic in: Portus's
// data planes, which run beside their Gateways in Namespace; Portus's own
// pods; and Envoy's proxies, which run in Envoy Gateway's namespace.
func FromGateways() []networkingv1.NetworkPolicyPeer {
	return []networkingv1.NetworkPolicyPeer{
		{
			NamespaceSelector: namespaceNamed(Namespace),
			PodSelector: &metav1.LabelSelector{MatchLabels: map[string]string{
				"app.kubernetes.io/managed-by": "portus-gateway",
				"app.kubernetes.io/component":  "dataplane",
			}},
		},
		{NamespaceSelector: namespaceNamed(portusNamespace)},
		{NamespaceSelector: namespaceNamed(envoyNamespace)},
	}
}

// FromVPN is the VPN server, through which full peers reach the cluster's
// Services; it masquerades, so their traffic comes from its pod.
func FromVPN() networkingv1.NetworkPolicyPeer {
	return networkingv1.NetworkPolicyPeer{
		NamespaceSelector: namespaceNamed(Namespace),
		PodSelector:       &metav1.LabelSelector{MatchLabels: map[string]string{"app.kubernetes.io/name": "k8scmdr-vpn"}},
	}
}

// FromReaper is the reaper, which deletes expired sandboxes' tenants.
func FromReaper() networkingv1.NetworkPolicyPeer {
	return networkingv1.NetworkPolicyPeer{
		NamespaceSelector: namespaceNamed(Namespace),
		PodSelector:       &metav1.LabelSelector{MatchLabels: map[string]string{"app.kubernetes.io/name": "k8scmdr-reaper"}},
	}
}

// FromCloudNativePG admits the CloudNativePG operator to the status port
// of a Cluster's instances, through which it reports on, promotes and
// rolls them. Only an admin can run pods in its namespace.
func FromCloudNativePG() networkingv1.NetworkPolicyIngressRule {
	tcp := corev1.ProtocolTCP
	status := intstr.FromInt(8000)
	return networkingv1.NetworkPolicyIngressRule{
		From:  []networkingv1.NetworkPolicyPeer{{NamespaceSelector: namespaceNamed(cnpgNamespace)}},
		Ports: []networkingv1.NetworkPolicyPort{{Protocol: &tcp, Port: &status}},
	}
}

func namespaceNamed(ns string) *metav1.LabelSelector {
	return &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": ns}}
}

// ApplyNetworkPolicy creates np in ns, or brings the one of its name that
// k8scmdr made up to date. One of that name k8scmdr did not make is an
// error: it would otherwise be taken over.
func ApplyNetworkPolicy(ctx context.Context, k kubernetes.Interface, ns string, np *networkingv1.NetworkPolicy) error {
	np = np.DeepCopy()
	if np.Labels == nil {
		np.Labels = map[string]string{}
	}
	np.Labels[ManagedLabel] = "true"
	nps := k.NetworkingV1().NetworkPolicies(ns)
	cur, err := nps.Get(ctx, np.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = nps.Create(ctx, np, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	if cur.Labels[ManagedLabel] != "true" {
		return fmt.Errorf("NetworkPolicy %s/%s exists and k8scmdr did not make it; delete it to have k8scmdr make it", ns, np.Name)
	}
	if cur.Labels == nil {
		cur.Labels = map[string]string{}
	}
	maps.Copy(cur.Labels, np.Labels)
	cur.Spec = np.Spec
	_, err = nps.Update(ctx, cur, metav1.UpdateOptions{})
	return err
}

package platform

import (
	"context"
	"strings"
	"testing"

	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestApplyNetworkPolicy(t *testing.T) {
	ctx := context.Background()
	np := func() *networkingv1.NetworkPolicy {
		return &networkingv1.NetworkPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: "p"},
			Spec:       networkingv1.NetworkPolicySpec{Ingress: []networkingv1.NetworkPolicyIngressRule{{From: FromGateways()}}},
		}
	}
	k := fake.NewClientset(&networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "theirs"}})
	if err := ApplyNetworkPolicy(ctx, k, "ns", np()); err != nil {
		t.Fatal(err)
	}
	changed := np()
	changed.Spec.Ingress = append(changed.Spec.Ingress, networkingv1.NetworkPolicyIngressRule{From: []networkingv1.NetworkPolicyPeer{FromVPN()}})
	if err := ApplyNetworkPolicy(ctx, k, "ns", changed); err != nil {
		t.Fatal(err)
	}
	got, err := k.NetworkingV1().NetworkPolicies("ns").Get(ctx, "p", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Spec.Ingress) != 2 || got.Labels[ManagedLabel] != "true" {
		t.Errorf("after an update: %+v", got)
	}
	if err := ApplyNetworkPolicy(ctx, k, "theirs", np()); err == nil || !strings.Contains(err.Error(), "did not make it") {
		t.Errorf("someone else's policy: err = %v", err)
	}
}

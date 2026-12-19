package sandbox

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// `cluster down` counts on Names: a namespace that only carries a
// sandbox's label is not a sandbox.
func TestNames(t *testing.T) {
	ns := func(name, sandbox string) *corev1.Namespace {
		n := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}}
		if sandbox != "" {
			n.Labels = map[string]string{LabelSandbox: sandbox}
		}
		return n
	}
	k := fake.NewClientset(ns("sbx-bob", "bob"), ns("sbx-alice", "alice"), ns("apps", "alice"), ns("kube-system", ""))
	got, err := Names(context.Background(), k)
	if err != nil || strings.Join(got, ",") != "alice,bob" {
		t.Fatalf("Names = %v, %v; want alice,bob", got, err)
	}
}

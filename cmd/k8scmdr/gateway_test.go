package main

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/state"
)

// A sandbox deploy on a cluster that runs a gateway installs nothing, so an
// older k8scmdr may do it; installing the first gateway it may not.
func TestCheckGatewayVersion(t *testing.T) {
	defer func(v string) { version = v }(version)
	version = "0.1.9"
	c := &v1alpha1.Cluster{}
	c.Name = "dev"
	c.Annotations = map[string]string{state.AnnotationWrittenBy: "v0.2.0"}
	ctx := context.Background()
	if err := checkGatewayVersion(ctx, fake.NewClientset(), c); err == nil || !strings.Contains(err.Error(), "upgrade k8scmdr to v0.2.0") {
		t.Fatalf("no gateway yet: err = %v", err)
	}
	portus := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "portus-system"}}
	if err := checkGatewayVersion(ctx, fake.NewClientset(portus), c); err != nil {
		t.Fatalf("gateway installed: err = %v", err)
	}
}

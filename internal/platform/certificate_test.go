package platform

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
)

func certWith(issuing map[string]any) *unstructured.Unstructured {
	c := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "cert-manager.io/v1",
		"kind":       "Certificate",
		"metadata":   map[string]any{"name": wildcardCertificate, "namespace": Namespace},
	}}
	if issuing != nil {
		_ = unstructured.SetNestedSlice(c.Object, []any{
			map[string]any{"type": "Ready", "status": "False", "reason": "DoesNotExist"},
			issuing,
		}, "status", "conditions")
	}
	return c
}

func issuing(t *testing.T, d *dynfake.FakeDynamicClient) map[string]any {
	t.Helper()
	c, err := d.Resource(certificates).Namespace(Namespace).Get(context.Background(), wildcardCertificate, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	conds, _, _ := unstructured.NestedSlice(c.Object, "status", "conditions")
	for _, x := range conds {
		if m := x.(map[string]any); m["type"] == "Issuing" {
			return m
		}
	}
	return nil
}

func TestRetryFailedCertificate(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	gvr := map[schema.GroupVersionResource]string{certificates: "CertificateList"}
	failed := map[string]any{"type": "Issuing", "status": "False", "reason": "Failed", "message": "Failed to finalize Order: 404"}
	d := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), gvr, certWith(failed))
	var log bytes.Buffer
	if err := retryFailedCertificate(ctx, d, &log, now); err != nil {
		t.Fatal(err)
	}
	if m := issuing(t, d); m["status"] != "True" || m["reason"] != "ManuallyTriggered" || m["lastTransitionTime"] != "2026-12-11T00:00:00Z" {
		t.Errorf("Issuing = %v", m)
	}
	if !strings.Contains(log.String(), "Failed to finalize Order: 404") {
		t.Errorf("log = %q", log.String())
	}

	// One that is issuing, or never failed, is left alone.
	for _, cond := range []map[string]any{
		{"type": "Issuing", "status": "True", "reason": "DoesNotExist"},
		nil,
	} {
		d := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), gvr, certWith(cond))
		if err := retryFailedCertificate(ctx, d, &bytes.Buffer{}, now); err != nil {
			t.Fatal(err)
		}
		if m := issuing(t, d); cond != nil && m["reason"] != cond["reason"] {
			t.Errorf("changed %v to %v", cond, m)
		}
	}

	// No Certificate yet: nothing to do.
	empty := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), gvr)
	if err := retryFailedCertificate(ctx, empty, &bytes.Buffer{}, now); err != nil {
		t.Fatal(err)
	}
}

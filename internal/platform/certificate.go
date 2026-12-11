package platform

import (
	"context"
	"fmt"
	"io"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

var certificates = schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}

// wildcardCertificate is the platform chart's Certificate.
const wildcardCertificate = "wildcard"

// retryFailedCertificate asks cert-manager to issue the wildcard again now
// when its last attempt failed. After a failure cert-manager waits an hour
// before trying again, so a transient ACME error (Let's Encrypt answering
// 404 while finalizing an order, say) would fail every `cluster up` in that
// hour. This is what `cmctl renew` does: it sets the Issuing condition.
func retryFailedCertificate(ctx context.Context, d dynamic.Interface, w io.Writer, now time.Time) error {
	c, err := d.Resource(certificates).Namespace(Namespace).Get(ctx, wildcardCertificate, metav1.GetOptions{})
	if apierrors.IsNotFound(err) { // no Certificate yet, or no cert-manager
		return nil
	}
	if err != nil {
		return err
	}
	conds, _, _ := unstructured.NestedSlice(c.Object, "status", "conditions")
	i := -1
	for j, x := range conds {
		m, _ := x.(map[string]any)
		if m["type"] == "Issuing" {
			i = j
		}
	}
	if i < 0 {
		return nil
	}
	m, _ := conds[i].(map[string]any)
	if m["status"] != "False" || m["reason"] != "Failed" {
		return nil
	}
	conds[i] = map[string]any{
		"type":               "Issuing",
		"status":             "True",
		"reason":             "ManuallyTriggered",
		"message":            "Re-issued by k8scmdr after a failed attempt",
		"lastTransitionTime": now.UTC().Format(time.RFC3339),
	}
	if err := unstructured.SetNestedSlice(c.Object, conds, "status", "conditions"); err != nil {
		return err
	}
	if _, err := d.Resource(certificates).Namespace(Namespace).UpdateStatus(ctx, c, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("re-issuing the wildcard certificate: %w", err)
	}
	fmt.Fprintf(w, "platform: the wildcard certificate's last attempt failed (%v); asked cert-manager to try again now\n", m["message"])
	return nil
}

package platform

import (
	"context"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

// ClientCAConfigMap, in Namespace, holds the CAs the HTTPS listener trusts
// for client certificates, under ClientCAKey: the key Gateway API's
// frontend validation reads.
const (
	ClientCAConfigMap = "k8scmdr-client-ca"
	ClientCAKey       = "ca.crt"
)

// clientTrustBundles are the ClusterTrustBundles c's gateway trusts for
// client certificates, or nil when it asks for none.
func clientTrustBundles(c *v1alpha1.Cluster) []string {
	if g := c.Spec.Gateway; g != nil && g.ClientCertificates != nil {
		return g.ClientCertificates.TrustBundles
	}
	return nil
}

// SyncClientCA copies the named ClusterTrustBundles into ClientCAConfigMap,
// in order, creating Namespace if need be. With no names it deletes the
// copy. It changes nothing when a bundle is missing or empty: the gateway
// stops serving HTTPS on a port whose CA reference has no certificates.
// It reports whether the ConfigMap changed.
func SyncClientCA(ctx context.Context, k kubernetes.Interface, names []string) (bool, error) {
	cms := k.CoreV1().ConfigMaps(Namespace)
	if len(names) == 0 {
		err := cms.Delete(ctx, ClientCAConfigMap, metav1.DeleteOptions{})
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return err == nil, err
	}
	var bundle strings.Builder
	for _, name := range names {
		ctb, err := k.CertificatesV1().ClusterTrustBundles().Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return false, fmt.Errorf("ClusterTrustBundle %s does not exist; create it, or remove it from spec.gateway.clientCertificates", name)
		}
		if err != nil {
			return false, fmt.Errorf("ClusterTrustBundle %s: %w", name, err)
		}
		pem := strings.TrimSpace(ctb.Spec.TrustBundle)
		if pem == "" {
			return false, fmt.Errorf("ClusterTrustBundle %s holds no certificates", name)
		}
		bundle.WriteString(pem + "\n")
	}
	data := map[string]string{ClientCAKey: bundle.String()}

	cur, err := cms.Get(ctx, ClientCAConfigMap, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		// Get first: the reaper may not create namespaces, and its own exists.
		if _, err := k.CoreV1().Namespaces().Get(ctx, Namespace, metav1.GetOptions{}); apierrors.IsNotFound(err) {
			_, err = k.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: Namespace}}, metav1.CreateOptions{})
			if err != nil && !apierrors.IsAlreadyExists(err) {
				return false, err
			}
		} else if err != nil {
			return false, err
		}
		_, err = cms.Create(ctx, &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: ClientCAConfigMap, Labels: map[string]string{ManagedLabel: "true"}},
			Data:       data,
		}, metav1.CreateOptions{})
		return err == nil, err
	}
	if err != nil {
		return false, err
	}
	if cur.Labels[ManagedLabel] != "true" {
		return false, fmt.Errorf("ConfigMap %s/%s exists and k8scmdr did not make it; remove it", Namespace, ClientCAConfigMap)
	}
	if cur.Data[ClientCAKey] == data[ClientCAKey] && len(cur.Data) == 1 {
		return false, nil
	}
	cur.Data = data
	_, err = cms.Update(ctx, cur, metav1.UpdateOptions{})
	return err == nil, err
}

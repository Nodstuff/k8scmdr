package platform

import (
	"context"
	"fmt"
	"strings"
	"time"

	certv1 "k8s.io/api/certificates/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
)

// GatewayClientCA is the ClusterTrustBundle holding the CA that signs the
// certificate the Gateways present to backends
// (spec.gateway.backendClientCertificate).
const GatewayClientCA = "k8scmdr-gateway-client-ca"

// gatewayClientCASecret is where cert-manager keeps that CA, in Namespace.
const gatewayClientCASecret = "gateway-client-ca"

// publishGatewayClientCA copies the CA cert-manager issued into
// GatewayClientCA, waiting up to timeout for it to be issued. Off, it
// deletes the bundle if k8scmdr made it.
func publishGatewayClientCA(ctx context.Context, k kubernetes.Interface, on bool, timeout time.Duration) error {
	ctbs := k.CertificatesV1().ClusterTrustBundles()
	cur, err := ctbs.Get(ctx, GatewayClientCA, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	exists := err == nil
	if exists && cur.Labels[ManagedLabel] != "true" {
		return fmt.Errorf("ClusterTrustBundle %s exists and k8scmdr did not make it; remove it", GatewayClientCA)
	}
	if !on {
		if !exists {
			return nil
		}
		return ctbs.Delete(ctx, GatewayClientCA, metav1.DeleteOptions{})
	}

	var pem string
	err = wait.PollUntilContextTimeout(ctx, 2*time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		s, err := k.CoreV1().Secrets(Namespace).Get(ctx, gatewayClientCASecret, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		pem = strings.TrimSpace(string(s.Data["ca.crt"]))
		return pem != "", nil
	})
	if err != nil {
		return fmt.Errorf("cert-manager has not issued the gateway's client CA (%w); see `kubectl -n %s describe certificate %s`, then run cluster up again", err, Namespace, gatewayClientCASecret)
	}
	if !exists {
		_, err = ctbs.Create(ctx, &certv1.ClusterTrustBundle{
			ObjectMeta: metav1.ObjectMeta{Name: GatewayClientCA, Labels: map[string]string{ManagedLabel: "true"}},
			Spec:       certv1.ClusterTrustBundleSpec{TrustBundle: pem},
		}, metav1.CreateOptions{})
		return err
	}
	if cur.Spec.TrustBundle == pem {
		return nil
	}
	cur.Spec.TrustBundle = pem
	_, err = ctbs.Update(ctx, cur, metav1.UpdateOptions{})
	return err
}

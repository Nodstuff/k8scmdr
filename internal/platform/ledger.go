package platform

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"slices"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

const (
	// LedgerAdminSecret is the ledger's admin token, which the Portus chart
	// generates (key token). It is the only token the ledger has: it reads
	// all usage and administers every key.
	LedgerAdminSecret = "portus-gateway-ledger-admin"
	// WebhookSecret is the HMAC key k8scmdr generates for the ledger's
	// webhook when the spec names no Secret of its own (key secret).
	WebhookSecret = "k8scmdr-ledger-webhook"

	// copyLabel marks a Secret k8scmdr copied from portus-system into a
	// ledger client's namespace; copySource says which one.
	copyLabel  = "k8scmdr.dev/ledger-copy"
	copySource = "k8scmdr.dev/copied-from"
)

// webhookSecret is the Secret the ledger reads its webhook key from, and
// that key: the spec's, or the one k8scmdr generates.
func webhookSecret(w *v1alpha1.PortusWebhook) (name, key string) {
	if w.SecretName == "" {
		return WebhookSecret, "secret"
	}
	key = w.SecretKey
	if key == "" {
		key = "secret"
	}
	return w.SecretName, key
}

// ensureWebhookSecret creates the generated webhook key in portus-system,
// once, before Portus is installed: the ledger does not start without it.
// A Secret the spec names is the cluster owner's to create.
func ensureWebhookSecret(ctx context.Context, k kubernetes.Interface, ai *v1alpha1.PortusAIGateway, random io.Reader) error {
	if ai == nil || ai.Webhook == nil || ai.Webhook.SecretName != "" {
		return nil
	}
	if _, err := k.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: portusNamespace}}, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return err
	}
	_, err := k.CoreV1().Secrets(portusNamespace).Get(ctx, WebhookSecret, metav1.GetOptions{})
	if err == nil || !apierrors.IsNotFound(err) {
		return err
	}
	b := make([]byte, 32)
	if _, err := io.ReadFull(random, b); err != nil {
		return err
	}
	_, err = k.CoreV1().Secrets(portusNamespace).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: WebhookSecret, Labels: map[string]string{ManagedLabel: "true"}},
		StringData: map[string]string{"secret": hex.EncodeToString(b)},
	}, metav1.CreateOptions{})
	return err
}

// shareLedgerSecrets copies the ledger's admin token, and the webhook's key
// when there is a webhook, into every ledger client's namespace under the
// same names, so a tenant never copies them by hand. Copies in namespaces no
// longer listed are deleted. A namespace that does not exist yet is skipped:
// the next `cluster up` or `bootstrap` copies into it.
func shareLedgerSecrets(ctx context.Context, k kubernetes.Interface, ai *v1alpha1.PortusAIGateway, w io.Writer) error {
	var sources []string
	var clients []string
	if ai != nil {
		sources = append(sources, LedgerAdminSecret)
		if ai.Webhook != nil {
			name, _ := webhookSecret(ai.Webhook)
			sources = append(sources, name)
		}
		clients = ai.LedgerClients
	}
	for _, ns := range clients {
		if _, err := k.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{}); apierrors.IsNotFound(err) {
			fmt.Fprintf(w, "platform: ledger client namespace %s does not exist yet; its ledger Secrets are copied by the next `cluster up`\n", ns)
			continue
		} else if err != nil {
			return err
		}
		for _, name := range sources {
			if err := copySecret(ctx, k, name, ns); err != nil {
				return fmt.Errorf("copying %s/%s to %s: %w", portusNamespace, name, ns, err)
			}
		}
	}
	// Copies k8scmdr made earlier that the spec no longer asks for.
	old, err := k.CoreV1().Secrets("").List(ctx, metav1.ListOptions{LabelSelector: copyLabel + "=true"})
	if err != nil {
		return err
	}
	for _, s := range old.Items {
		if slices.Contains(clients, s.Namespace) && slices.Contains(sources, s.Name) {
			continue
		}
		if err := k.CoreV1().Secrets(s.Namespace).Delete(ctx, s.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		fmt.Fprintf(w, "platform: removed the ledger Secret %s from %s\n", s.Name, s.Namespace)
	}
	return nil
}

// copySecret makes ns/name hold portus-system/name's data. A Secret of that
// name k8scmdr did not copy is left alone unless it already holds the same
// data, in which case it is taken over.
func copySecret(ctx context.Context, k kubernetes.Interface, name, ns string) error {
	src, err := k.CoreV1().Secrets(portusNamespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	labels := map[string]string{copyLabel: "true"}
	annotations := map[string]string{copySource: portusNamespace + "/" + name}
	dst, err := k.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = k.CoreV1().Secrets(ns).Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels, Annotations: annotations},
			Type:       src.Type,
			Data:       src.Data,
		}, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	if dst.Labels[copyLabel] != "true" && !maps.EqualFunc(dst.Data, src.Data, func(a, b []byte) bool { return string(a) == string(b) }) {
		return fmt.Errorf("%s/%s exists with other data and k8scmdr did not create it; delete it to have k8scmdr copy it", ns, name)
	}
	if dst.Labels == nil {
		dst.Labels = map[string]string{}
	}
	if dst.Annotations == nil {
		dst.Annotations = map[string]string{}
	}
	maps.Copy(dst.Labels, labels)
	maps.Copy(dst.Annotations, annotations)
	dst.Data = src.Data
	_, err = k.CoreV1().Secrets(ns).Update(ctx, dst, metav1.UpdateOptions{})
	return err
}

// randomReader is where generated keys come from; tests replace it.
var randomReader io.Reader = rand.Reader

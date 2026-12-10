package platform

import (
	"bytes"
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

func ns(name string) *corev1.Namespace {
	return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}}
}

func secret(ns, name, key, val string) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}, Data: map[string][]byte{key: []byte(val)}}
}

func TestWebhookSecretIsGeneratedOnce(t *testing.T) {
	ctx := context.Background()
	k := fake.NewClientset()
	ai := &v1alpha1.PortusAIGateway{Webhook: &v1alpha1.PortusWebhook{URL: "http://hub.apps.svc/events"}}
	if err := ensureWebhookSecret(ctx, k, ai, bytes.NewReader(bytes.Repeat([]byte{1}, 32))); err != nil {
		t.Fatal(err)
	}
	s, err := k.CoreV1().Secrets(portusNamespace).Get(ctx, WebhookSecret, metav1.GetOptions{})
	if err != nil || len(s.StringData["secret"]) != 64 {
		t.Fatalf("generated secret = %+v, %v", s, err)
	}
	// A second run keeps the key the ledger and its clients already hold.
	if err := ensureWebhookSecret(ctx, k, ai, bytes.NewReader(bytes.Repeat([]byte{2}, 32))); err != nil {
		t.Fatal(err)
	}
	if s2, _ := k.CoreV1().Secrets(portusNamespace).Get(ctx, WebhookSecret, metav1.GetOptions{}); s2.StringData["secret"] != s.StringData["secret"] {
		t.Error("the key was regenerated")
	}
	// A Secret the spec names is the owner's to create.
	k2 := fake.NewClientset()
	ai.Webhook.SecretName = "mine"
	if err := ensureWebhookSecret(ctx, k2, ai, bytes.NewReader(nil)); err != nil {
		t.Fatal(err)
	}
	if l, _ := k2.CoreV1().Secrets(portusNamespace).List(ctx, metav1.ListOptions{}); len(l.Items) != 0 {
		t.Errorf("created %v for a named Secret", l.Items)
	}
	if name, key := webhookSecret(ai.Webhook); name != "mine" || key != "secret" {
		t.Errorf("webhookSecret = %s, %s", name, key)
	}
}

func TestShareLedgerSecrets(t *testing.T) {
	ctx := context.Background()
	k := fake.NewClientset(
		ns(portusNamespace), ns("apps"), ns("other"),
		secret(portusNamespace, LedgerAdminSecret, "token", "admin"),
		secret(portusNamespace, WebhookSecret, "secret", "hmac"),
		// The same data, copied by hand before: taken over.
		secret("apps", LedgerAdminSecret, "token", "admin"),
	)
	ai := &v1alpha1.PortusAIGateway{
		Webhook:       &v1alpha1.PortusWebhook{URL: "http://hub.apps.svc/events"},
		LedgerClients: []string{"apps", "other", "missing"},
	}
	var log bytes.Buffer
	if err := shareLedgerSecrets(ctx, k, ai, &log); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"apps", "other"} {
		for name, want := range map[string]string{LedgerAdminSecret: "admin", WebhookSecret: "hmac"} {
			s, err := k.CoreV1().Secrets(n).Get(ctx, name, metav1.GetOptions{})
			if err != nil || string(s.Data[map[string]string{LedgerAdminSecret: "token", WebhookSecret: "secret"}[name]]) != want || s.Labels[copyLabel] != "true" {
				t.Errorf("%s/%s = %+v, %v", n, name, s, err)
			}
		}
	}
	if !strings.Contains(log.String(), "missing does not exist yet") {
		t.Errorf("log = %q", log.String())
	}

	// Dropping a client removes what k8scmdr copied there, and nothing else.
	if _, err := k.CoreV1().Secrets("other").Create(ctx, secret("other", "theirs", "k", "v"), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	ai.LedgerClients = []string{"apps"}
	if err := shareLedgerSecrets(ctx, k, ai, &log); err != nil {
		t.Fatal(err)
	}
	if l, _ := k.CoreV1().Secrets("other").List(ctx, metav1.ListOptions{}); len(l.Items) != 1 || l.Items[0].Name != "theirs" {
		t.Errorf("other has %v", l.Items)
	}
	// Turning the AI gateway off removes every copy.
	if err := shareLedgerSecrets(ctx, k, nil, &log); err != nil {
		t.Fatal(err)
	}
	if l, _ := k.CoreV1().Secrets("apps").List(ctx, metav1.ListOptions{}); len(l.Items) != 0 {
		t.Errorf("apps still has %v", l.Items)
	}
}

func TestShareLedgerSecretsLeavesOtherData(t *testing.T) {
	ctx := context.Background()
	k := fake.NewClientset(
		ns(portusNamespace), ns("apps"),
		secret(portusNamespace, LedgerAdminSecret, "token", "admin"),
		secret("apps", LedgerAdminSecret, "token", "something-else"),
	)
	err := shareLedgerSecrets(ctx, k, &v1alpha1.PortusAIGateway{LedgerClients: []string{"apps"}}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "exists with other data") {
		t.Fatalf("err = %v", err)
	}
	if s, _ := k.CoreV1().Secrets("apps").Get(ctx, LedgerAdminSecret, metav1.GetOptions{}); string(s.Data["token"]) != "something-else" {
		t.Error("overwrote a Secret k8scmdr did not make")
	}
}

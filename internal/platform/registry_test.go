package platform

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
	"golang.org/x/crypto/bcrypt"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

func TestRegistryLogin(t *testing.T) {
	ctx := context.Background()
	ns := func(n string) *corev1.Namespace { return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: n}} }
	k := fake.NewClientset(ns("hub"))

	if a, err := RegistryAuth(ctx, k); err != nil || a != authn.Anonymous {
		t.Fatalf("before push auth: %v, %v", a, err)
	}
	for range 2 { // the second run must not change the password
		if err := ensureRegistryLogin(ctx, k); err != nil {
			t.Fatal(err)
		}
	}
	a, err := RegistryAuth(ctx, k)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := a.Authorization()
	if err != nil || cfg.Password == "" {
		t.Fatalf("login = %v, %v", cfg, err)
	}
	src, _ := k.CoreV1().Secrets(Namespace).Get(ctx, RegistrySecret, metav1.GetOptions{})
	user, hash, _ := strings.Cut(strings.TrimSpace(string(src.Data["htpasswd"])), ":")
	if user != cfg.Username || bcrypt.CompareHashAndPassword([]byte(hash), []byte(cfg.Password)) != nil {
		t.Fatal("Zot's htpasswd does not accept the login")
	}

	share := func(clients ...v1alpha1.RegistryClient) {
		t.Helper()
		r := &v1alpha1.RegistrySpec{PushAuth: &v1alpha1.RegistryPushAuth{Clients: clients}}
		if err := shareRegistryLogin(ctx, k, r, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	share(v1alpha1.RegistryClient{Namespace: "hub", SecretName: "push-login"}, v1alpha1.RegistryClient{Namespace: "not-there-yet"})
	got, err := k.CoreV1().Secrets("hub").Get(ctx, "push-login", metav1.GetOptions{})
	if err != nil || string(got.Data["password"]) != cfg.Password || len(got.Data) != 2 {
		t.Fatalf("hub's copy has keys %d, %v", len(got.Data), err)
	}
	share(v1alpha1.RegistryClient{Namespace: "hub"})
	if _, err := k.CoreV1().Secrets("hub").Get(ctx, "push-login", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("hub keeps the old copy after its name changed: %v", err)
	}
	if _, err := k.CoreV1().Secrets("hub").Get(ctx, RegistrySecret, metav1.GetOptions{}); err != nil {
		t.Errorf("no copy under the default name: %v", err)
	}
	if err := shareRegistryLogin(ctx, k, nil, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := k.CoreV1().Secrets("hub").Get(ctx, RegistrySecret, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("hub keeps the login after leaving the spec: %v", err)
	}
	if _, err := k.CoreV1().Secrets(Namespace).Get(ctx, RegistrySecret, metav1.GetOptions{}); err != nil {
		t.Errorf("cleaning up copies deleted the login itself: %v", err)
	}
}

func TestZotPushAuthConfig(t *testing.T) {
	type policy struct {
		Users, Actions []string
	}
	var cfg struct {
		HTTP struct {
			Auth struct {
				Htpasswd struct{ Path string }
			}
			AccessControl struct {
				Repositories map[string]struct {
					AnonymousPolicy []string
					DefaultPolicy   []string
					Policies        []policy
				}
			}
		}
	}
	if err := json.Unmarshal([]byte(zotPushAuthConfig), &cfg); err != nil {
		t.Fatal(err)
	}
	all := cfg.HTTP.AccessControl.Repositories["**"]
	if strings.Join(all.AnonymousPolicy, ",") != "read" || len(all.DefaultPolicy) != 0 || len(all.Policies) != 1 || all.Policies[0].Users[0] != registryUser {
		t.Errorf("access = %+v; want anonymous read, and writes for %s only", all, registryUser)
	}
	for _, c := range Components(Options{RegistryPushAuth: true}) {
		if c.Release != "zot" {
			continue
		}
		m := c.Values["externalSecrets"].([]any)[0].(map[string]any)
		if m["secretName"] != RegistrySecret || cfg.HTTP.Auth.Htpasswd.Path != m["mountPath"].(string)+"/htpasswd" {
			t.Errorf("Zot reads %s, but the mount is %v", cfg.HTTP.Auth.Htpasswd.Path, m)
		}
	}
}

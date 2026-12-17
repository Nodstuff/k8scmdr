package platform

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/google/go-containerregistry/pkg/authn"
	"golang.org/x/crypto/bcrypt"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

const (
	// RegistrySecret, in Namespace, is the registry's push login: username,
	// password and the htpasswd file Zot reads. Client namespaces get copies
	// with only username and password.
	RegistrySecret = "k8scmdr-registry-push"
	registryUser   = "k8scmdr"
	// registryCopyLabel marks the copies. It is not copyLabel: the ledger
	// deletes every Secret with that one it does not know.
	registryCopyLabel = "k8scmdr.dev/registry-login"
)

// ensureRegistryLogin creates RegistrySecret once. Deleting the Secret and
// bootstrapping changes the password: Zot reloads the file when the kubelet
// updates the mount.
func ensureRegistryLogin(ctx context.Context, k kubernetes.Interface) error {
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: Namespace}}
	if _, err := k.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return err
	}
	_, err := k.CoreV1().Secrets(Namespace).Get(ctx, RegistrySecret, metav1.GetOptions{})
	if err == nil || !apierrors.IsNotFound(err) {
		return err
	}
	password := rand.Text()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	_, err = k.CoreV1().Secrets(Namespace).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: RegistrySecret, Labels: map[string]string{ManagedLabel: "true"}},
		Data: map[string][]byte{
			"username": []byte(registryUser),
			"password": []byte(password),
			"htpasswd": []byte(registryUser + ":" + string(hash) + "\n"),
		},
	}, metav1.CreateOptions{})
	return err
}

// shareRegistryLogin copies the login into each client namespace, and
// deletes copies the spec no longer asks for.
func shareRegistryLogin(ctx context.Context, k kubernetes.Interface, r *v1alpha1.RegistrySpec, w io.Writer) error {
	var clients []v1alpha1.RegistryClient
	if r != nil && r.PushAuth != nil {
		clients = r.PushAuth.Clients
	}
	if len(clients) > 0 {
		src, err := k.CoreV1().Secrets(Namespace).Get(ctx, RegistrySecret, metav1.GetOptions{})
		if err != nil {
			return err
		}
		login := map[string][]byte{"username": src.Data["username"], "password": src.Data["password"]}
		for _, c := range clients {
			if err := putRegistryLogin(ctx, k, c.Namespace, copyName(c), login, w); err != nil {
				return fmt.Errorf("copying it to %s: %w", c.Namespace, err)
			}
		}
	}
	old, err := k.CoreV1().Secrets("").List(ctx, metav1.ListOptions{LabelSelector: registryCopyLabel})
	if err != nil {
		return err
	}
	for _, s := range old.Items {
		if slices.ContainsFunc(clients, func(c v1alpha1.RegistryClient) bool {
			return c.Namespace == s.Namespace && copyName(c) == s.Name
		}) {
			continue
		}
		if err := k.CoreV1().Secrets(s.Namespace).Delete(ctx, s.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		fmt.Fprintf(w, "platform: removed the registry's login from %s\n", s.Namespace)
	}
	return nil
}

func copyName(c v1alpha1.RegistryClient) string {
	if c.SecretName != "" {
		return c.SecretName
	}
	return RegistrySecret
}

func putRegistryLogin(ctx context.Context, k kubernetes.Interface, ns, name string, login map[string][]byte, w io.Writer) error {
	if _, err := k.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{}); apierrors.IsNotFound(err) {
		fmt.Fprintf(w, "platform: registry client namespace %s does not exist yet; the next `cluster up` or `bootstrap` copies the login into it\n", ns)
		return nil
	} else if err != nil {
		return err
	}
	secrets := k.CoreV1().Secrets(ns)
	dst, err := secrets.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = secrets.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{registryCopyLabel: "true"}},
			Data:       login,
		}, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	if dst.Labels[registryCopyLabel] != "true" {
		return fmt.Errorf("Secret %s exists and k8scmdr did not create it; delete it to have k8scmdr copy the login", name)
	}
	if maps.EqualFunc(dst.Data, login, func(a, b []byte) bool { return string(a) == string(b) }) {
		return nil
	}
	dst.Data = login
	_, err = secrets.Update(ctx, dst, metav1.UpdateOptions{})
	return err
}

// RegistryAuth is the login k8scmdr pushes to and deletes from the cluster's
// registry with: anonymous when the cluster never had push auth.
func RegistryAuth(ctx context.Context, k kubernetes.Interface) (authn.Authenticator, error) {
	s, err := k.CoreV1().Secrets(Namespace).Get(ctx, RegistrySecret, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return authn.Anonymous, nil
	}
	if err != nil {
		return nil, fmt.Errorf("the registry's login: %w", err)
	}
	return &authn.Basic{Username: string(s.Data["username"]), Password: string(s.Data["password"])}, nil
}

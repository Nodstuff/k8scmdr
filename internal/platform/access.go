package platform

import (
	"context"
	"fmt"
	"io"
	"slices"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

const (
	// AccessUserPrefix and AccessGroup are the user and group a namespaced
	// identity (spec.access.namespaced) is to Kubernetes: its kubeconfig
	// impersonates them.
	AccessUserPrefix = "k8scmdr:access:"
	AccessGroup      = "k8scmdr:access"
	// accessRole is the platform chart's ClusterRole they are bound to.
	accessRole = "k8scmdr-namespaced"
	// accessLabel marks a RoleBinding k8scmdr made for an identity, by name.
	accessLabel = "k8scmdr.dev/access"
	// sandboxOwnerLabel is project.LabelOwner, which a sandbox's namespace
	// carries (project imports this package, so it cannot be used here).
	sandboxOwnerLabel = "k8scmdr.dev/owner"
)

// AccessUser is the Kubernetes user of the namespaced identity name.
func AccessUser(name string) string { return AccessUserPrefix + name }

func accessBinding(name string) string { return "k8scmdr-access-" + name }

// grantNamespaced binds each namespaced identity to accessRole in each of
// its namespaces, creating namespaces that do not exist yet, and deletes
// bindings k8scmdr made that the spec no longer asks for. Namespaces are
// never deleted: they hold the tenant's work.
func grantNamespaced(ctx context.Context, k kubernetes.Interface, ids []v1alpha1.NamespacedAccess, w io.Writer) error {
	want := map[string]bool{} // namespace/binding
	for _, id := range ids {
		for _, ns := range id.Namespaces {
			if err := notASandbox(ctx, k, id.Name, ns); err != nil {
				return err
			}
		}
	}
	for _, id := range ids {
		for _, ns := range id.Namespaces {
			if err := ensureNamespace(ctx, k, ns, w, id.Name); err != nil {
				return err
			}
			if err := bindAccess(ctx, k, id.Name, ns); err != nil {
				return fmt.Errorf("access %s in %s: %w", id.Name, ns, err)
			}
			want[ns+"/"+accessBinding(id.Name)] = true
		}
	}
	old, err := k.RbacV1().RoleBindings("").List(ctx, metav1.ListOptions{LabelSelector: accessLabel})
	if err != nil {
		return err
	}
	for _, b := range old.Items {
		if want[b.Namespace+"/"+b.Name] {
			continue
		}
		if err := k.RbacV1().RoleBindings(b.Namespace).Delete(ctx, b.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		fmt.Fprintf(w, "platform: %s no longer has access to %s\n", b.Labels[accessLabel], b.Namespace)
	}
	return nil
}

// notASandbox refuses a sandbox's namespace: its owner decides who changes
// it, and `down` deletes it.
func notASandbox(ctx context.Context, k kubernetes.Interface, who, ns string) error {
	n, err := k.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if owner, ok := n.Labels[sandboxOwnerLabel]; ok {
		return fmt.Errorf("access %s: namespace %s is %s's sandbox; a namespaced identity cannot be given a sandbox's namespace", who, ns, owner)
	}
	return nil
}

func ensureNamespace(ctx context.Context, k kubernetes.Interface, ns string, w io.Writer, who string) error {
	_, err := k.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}, metav1.CreateOptions{})
	switch {
	case apierrors.IsAlreadyExists(err):
		return nil
	case err != nil:
		return fmt.Errorf("creating namespace %s for access %s: %w", ns, who, err)
	}
	fmt.Fprintf(w, "platform: created namespace %s for access %s\n", ns, who)
	return nil
}

// bindAccess makes ns hold the RoleBinding for name. One of that name that
// k8scmdr did not make is left alone.
func bindAccess(ctx context.Context, k kubernetes.Interface, name, ns string) error {
	b := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:   accessBinding(name),
			Labels: map[string]string{accessLabel: name, ManagedLabel: "true"},
		},
		RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: accessRole},
		Subjects: []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: rbacv1.UserKind, Name: AccessUser(name)}},
	}
	cur, err := k.RbacV1().RoleBindings(ns).Get(ctx, b.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = k.RbacV1().RoleBindings(ns).Create(ctx, b, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	if cur.Labels[accessLabel] != name {
		return fmt.Errorf("RoleBinding %s exists and k8scmdr did not make it; delete it to have k8scmdr make it", b.Name)
	}
	if cur.RoleRef == b.RoleRef && slices.Equal(cur.Subjects, b.Subjects) {
		return nil
	}
	// The role a binding refers to cannot change; replace it.
	if err := k.RbacV1().RoleBindings(ns).Delete(ctx, b.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	_, err = k.RbacV1().RoleBindings(ns).Create(ctx, b, metav1.CreateOptions{})
	return err
}

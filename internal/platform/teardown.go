package platform

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
)

// keepNamespaces are left for terraform destroy to take with the cluster.
var keepNamespaces = []string{"default", "kube-system", "kube-public", "kube-node-lease"}

// Teardown deletes what the cluster created in AWS outside Terraform's
// state, so `terraform destroy` leaves nothing behind, in an order that
// keeps its own connection up until the end:
//
//  1. every custom resource of the operators (CloudNativePG clusters,
//     ExternalSecrets and the rest), while the operators still run to
//     finalize them, waiting until they are gone;
//  2. every namespace but the system ones, the operators' and k8scmdr's own,
//     and with them pods, LoadBalancer Services and PVCs; then the
//     operators' namespaces;
//  3. in k8scmdr's namespace, every workload but the VPN server, then every
//     PVC left in the cluster, then it waits for every PersistentVolume, and
//     so every EBS volume, to be gone;
//  4. k8scmdr's namespace, VPN included, without waiting: the API may only
//     be reachable through that VPN. Its load balancer is deleted by EKS's
//     control plane; the caller checks AWS that it is gone.
func (in *Installer) Teardown(ctx context.Context) error {
	cfg, err := clientcmd.BuildConfigFromFlags("", in.Kubeconfig)
	if err != nil {
		return err
	}
	k, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return err
	}
	d, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return err
	}
	return in.teardown(ctx, k, operatorClients{disc: k.Discovery(), dyn: d})
}

func (in *Installer) teardown(ctx context.Context, k kubernetes.Interface, oc operatorClients) error {
	timeout := in.Timeout
	if timeout == 0 {
		timeout = 10 * time.Minute
	}

	if err := oc.deleteOperatorObjects(ctx, func(f string, a ...any) { fmt.Fprintf(in.log(), f, a...) }, timeout); err != nil {
		return err
	}
	keep := append(slices.Clone(keepNamespaces), Namespace)
	for _, op := range allOperators {
		keep = append(keep, op.Namespace)
	}
	if err := in.deleteNamespaces(ctx, k, timeout, keep); err != nil {
		return err
	}
	// Nothing needs the operators now.
	if err := in.deleteNamespaces(ctx, k, timeout, append(slices.Clone(keepNamespaces), Namespace)); err != nil {
		return err
	}
	if err := in.stopAllButVPN(ctx, k); err != nil {
		return err
	}
	for _, ns := range append(slices.Clone(keepNamespaces), Namespace) {
		if err := k.CoreV1().PersistentVolumeClaims(ns).DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{}); err != nil {
			return err
		}
	}
	fmt.Fprintln(in.log(), "teardown: waiting for volumes to be deleted")
	var left []corev1.PersistentVolume
	if err := wait.PollUntilContextTimeout(ctx, 5*time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		pvs, err := k.CoreV1().PersistentVolumes().List(ctx, metav1.ListOptions{})
		if err != nil {
			return false, nil
		}
		left = pvs.Items
		return len(left) == 0, nil
	}); err != nil {
		var names []string
		for _, pv := range left {
			names = append(names, pv.Name)
		}
		return fmt.Errorf("volumes still present after %s: %v", timeout, names)
	}
	fmt.Fprintf(in.log(), "teardown: deleting namespace %s, the VPN server last\n", Namespace)
	if err := k.CoreV1().Namespaces().Delete(ctx, Namespace, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting namespace %s: %w", Namespace, err)
	}
	return nil
}

// stopAllButVPN deletes k8scmdr's own workloads except the VPN server, so
// their PVCs (Zot's) can go while the VPN still carries the connection.
func (in *Installer) stopAllButVPN(ctx context.Context, k kubernetes.Interface) error {
	// The chart labels the VPN server's objects with this name.
	notVPN := metav1.ListOptions{LabelSelector: "app.kubernetes.io/name!=k8scmdr-vpn"}
	apps := k.AppsV1()
	for name, del := range map[string]func() error{
		"deployments": func() error { return apps.Deployments(Namespace).DeleteCollection(ctx, metav1.DeleteOptions{}, notVPN) },
		"statefulsets": func() error {
			return apps.StatefulSets(Namespace).DeleteCollection(ctx, metav1.DeleteOptions{}, notVPN)
		},
		"daemonsets": func() error { return apps.DaemonSets(Namespace).DeleteCollection(ctx, metav1.DeleteOptions{}, notVPN) },
	} {
		if err := del(); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("deleting %s in %s: %w", name, Namespace, err)
		}
	}
	return nil
}

// deleteNamespaces deletes every namespace but keep and waits for them to
// be gone.
func (in *Installer) deleteNamespaces(ctx context.Context, k kubernetes.Interface, timeout time.Duration, keep []string) error {
	nss, err := k.CoreV1().Namespaces().List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	var deleting []string
	for _, ns := range nss.Items {
		if slices.Contains(keep, ns.Name) {
			continue
		}
		if err := k.CoreV1().Namespaces().Delete(ctx, ns.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("deleting namespace %s: %w", ns.Name, err)
		}
		deleting = append(deleting, ns.Name)
	}
	if len(deleting) == 0 {
		return nil
	}
	fmt.Fprintf(in.log(), "teardown: deleting namespaces %v\n", deleting)
	if err := wait.PollUntilContextTimeout(ctx, 5*time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		for _, name := range deleting {
			if _, err := k.CoreV1().Namespaces().Get(ctx, name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
				return false, nil
			}
		}
		return true, nil
	}); err != nil {
		return fmt.Errorf("waiting for namespaces %v to go: %w", deleting, err)
	}
	return nil
}

// OwnsNamespace says whether name is a namespace Kubernetes or the platform
// owns: the system ones (default, kube-*), k8scmdr's own, and those of its
// add-ons and operators. A sandbox never owns these, whatever their labels
// say.
func OwnsNamespace(name string) bool {
	return slices.Contains(keepNamespaces, name) || strings.HasPrefix(name, "kube-") ||
		slices.Contains([]string{Namespace, "cert-manager", envoyNamespace, portusNamespace}, name) ||
		slices.ContainsFunc(allOperators, func(op operator) bool { return op.Namespace == name })
}

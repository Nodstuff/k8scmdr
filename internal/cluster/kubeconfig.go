package cluster

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/yaml"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/platform"
)

// writeKubeconfig writes a standalone kubeconfig for the cluster that gets
// tokens from `aws eks get-token`, so it never holds a credential itself.
func (m *Manager) writeKubeconfig(c *v1alpha1.Cluster, eksName, endpoint, caData string) (string, error) {
	ctxName := "k8scmdr-" + c.Name
	args := []string{"eks", "get-token", "--cluster-name", eksName, "--region", c.Spec.AWS.Region, "--output", "json"}
	if m.AWSProfile != "" {
		args = append(args, "--profile", m.AWSProfile)
	}
	cfg := map[string]any{
		"apiVersion":      "v1",
		"kind":            "Config",
		"current-context": ctxName,
		"clusters": []any{map[string]any{
			"name":    ctxName,
			"cluster": map[string]any{"server": endpoint, "certificate-authority-data": caData},
		}},
		"users": []any{map[string]any{
			"name": ctxName,
			"user": map[string]any{"exec": map[string]any{
				"apiVersion":      "client.authentication.k8s.io/v1beta1",
				"command":         "aws",
				"args":            args,
				"interactiveMode": "Never",
			}},
		}},
		"contexts": []any{map[string]any{
			"name":    ctxName,
			"context": map[string]any{"cluster": ctxName, "user": ctxName},
		}},
	}
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(m.KubeconfigDir, 0o700); err != nil {
		return "", err
	}
	path := m.KubeconfigPath(c.Name)
	return path, os.WriteFile(path, data, 0o600)
}

// NamespacedKubeconfig writes a kubeconfig that acts as the cluster's
// namespaced identity as (spec.access.namespaced), from the one this
// machine reaches the cluster with now, and returns its path. It
// impersonates the identity's user, so Kubernetes allows it only what that
// user is bound to; its default namespace is the identity's first. Run it
// again after joining or leaving the cluster's VPN.
func (m *Manager) NamespacedKubeconfig(ctx context.Context, name, as string) (string, error) {
	c, err := m.Store.Get(ctx, name)
	if err != nil {
		return "", fmt.Errorf("cluster %s: %w", name, err)
	}
	var names []string
	var id *v1alpha1.NamespacedAccess
	if c.Spec.Access != nil {
		for i, a := range c.Spec.Access.Namespaced {
			names = append(names, a.Name)
			if a.Name == as {
				id = &c.Spec.Access.Namespaced[i]
			}
		}
	}
	if id == nil {
		if len(names) == 0 {
			return "", fmt.Errorf("cluster %s has no spec.access.namespaced identities; add %s there and run `k8scmdr cluster up`", name, as)
		}
		return "", fmt.Errorf("cluster %s has no namespaced identity %s; it has %s", name, as, strings.Join(names, ", "))
	}
	if _, err := m.Kubeconfig(ctx, name); err != nil {
		return "", err
	}
	from, err := m.reach(name)
	if err != nil {
		return "", err
	}
	to := filepath.Join(m.KubeconfigDir, name+".as-"+as+".yaml")
	return to, writeImpersonating(from, to, platform.AccessUser(as), platform.AccessGroup, id.Namespaces[0])
}

// writeImpersonating copies a kubeconfig, making every user impersonate
// user in group and every context default to namespace.
func writeImpersonating(from, to, user, group, namespace string) error {
	cfg, err := clientcmd.LoadFromFile(from)
	if err != nil {
		return err
	}
	for _, u := range cfg.AuthInfos {
		u.Impersonate = user
		u.ImpersonateGroups = []string{group}
	}
	for _, c := range cfg.Contexts {
		c.Namespace = namespace
	}
	b, err := clientcmd.Write(*cfg)
	if err != nil {
		return err
	}
	return os.WriteFile(to, b, 0o600)
}

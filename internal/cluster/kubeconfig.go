package cluster

import (
	"os"

	"sigs.k8s.io/yaml"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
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

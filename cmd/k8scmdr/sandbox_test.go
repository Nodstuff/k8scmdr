package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestClusterNamesSkipsOtherKubeconfigsOfACluster(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	dir := filepath.Join(cfg, "k8scmdr", "kubeconfig")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"dev.yaml", "dev.vpn.yaml", "dev.as-ci.yaml", "prod.yaml"} {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := clusterNames(); !slices.Equal(got, []string{"dev", "prod"}) {
		t.Fatalf("clusterNames = %v, want [dev prod]", got)
	}
}

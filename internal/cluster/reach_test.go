package cluster

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testKubeconfig = `apiVersion: v1
kind: Config
clusters:
- name: dev
  cluster: {server: "https://public.example.com", certificate-authority-data: Zm9v}
contexts:
- name: dev
  context: {cluster: dev, user: dev}
current-context: dev
users:
- name: dev
  user: {token: t}
`

func TestKubeconfigsPreferTunnel(t *testing.T) {
	dir, wg := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "dev.yaml"), []byte(testKubeconfig), 0o600); err != nil {
		t.Fatal(err)
	}
	k := Kubeconfigs{Dir: dir, WireGuardDir: wg, Dial: func(addr string) bool { return addr == "172.20.0.1:443" }}

	// Not joined: the public kubeconfig.
	if p, _ := k.Path("dev"); filepath.Base(p) != "dev.yaml" {
		t.Fatalf("without a VPN config got %s", p)
	}
	conf := "[Peer]\nAllowedIPs = 10.99.0.1/32, 172.20.0.0/16\n"
	if err := os.WriteFile(filepath.Join(wg, "k8scmdr-dev.conf"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := k.Path("dev")
	if err != nil || filepath.Base(p) != "dev.vpn.yaml" {
		t.Fatalf("with the tunnel up got %s, %v", p, err)
	}
	b, _ := os.ReadFile(p)
	if !strings.Contains(string(b), "https://172.20.0.1:443") || !strings.Contains(string(b), "Zm9v") {
		t.Fatalf("tunnel kubeconfig:\n%s", b)
	}
	// Tunnel down: back to public.
	k.Dial = func(string) bool { return false }
	if p, _ := k.Path("dev"); filepath.Base(p) != "dev.yaml" {
		t.Fatalf("with the tunnel down got %s", p)
	}
}

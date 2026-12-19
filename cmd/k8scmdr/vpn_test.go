package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/Nodstuff/k8scmdr/internal/vpn"
)

func TestWgQuickUp(t *testing.T) {
	for _, c := range []struct{ conf, cluster, want string }{
		{"/home/a/.config/k8scmdr/wireguard/k8scmdr-dev.conf", "dev", "sudo wg-quick up /home/a/.config/k8scmdr/wireguard/k8scmdr-dev.conf"},
		{"/w/k8scmdr-dev-euw2.conf", "dev-euw2", "sudo install -m 600 /w/k8scmdr-dev-euw2.conf /etc/wireguard/k8s-dev-euw2.conf && sudo wg-quick up k8s-dev-euw2"},
		{"/w/k8scmdr-staging-euw1.conf", "staging-euw1", "sudo install -m 600 /w/k8scmdr-staging-euw1.conf /etc/wireguard/k8s-stagin-"},
	} {
		if got := wgQuickUp(c.conf, c.cluster); !strings.HasPrefix(got, c.want) {
			t.Errorf("wgQuickUp(%s) = %q, want %q", c.cluster, got, c.want)
		}
	}
	// Long names that share a prefix must not share an interface.
	a, b := wgQuickUp("/w/k8scmdr-staging-euw1.conf", "staging-euw1"), wgQuickUp("/w/k8scmdr-staging-euw2.conf", "staging-euw2")
	ia, ib := a[strings.LastIndex(a, " ")+1:], b[strings.LastIndex(b, " ")+1:]
	if ia == ib || !wgInterface.MatchString(ia) || !wgInterface.MatchString(ib) {
		t.Errorf("interfaces %q and %q", ia, ib)
	}
}

func TestPeerLabel(t *testing.T) {
	for _, c := range []struct{ user, host, want string }{
		{"Alice", "Laptop.local", "alice-laptop"},
		{`CORP\bob`, "", "corp-bob"},
		{"carol", strings.Repeat("h", 56) + "-xyz", "carol-" + strings.Repeat("h", 56)},
	} {
		got := peerLabel(c.user, c.host)
		if got != c.want || len(validation.IsDNS1123Label(got)) > 0 {
			t.Errorf("peerLabel(%q, %q) = %q, want %q", c.user, c.host, got, c.want)
		}
	}
}

func TestEnsureResolverRefusesUnsafeDomains(t *testing.T) {
	for _, d := range []string{"dev.example.com$(id)", "dev.example.com\"; id; \"", "../../etc/sudoers", "dev..example.com"} {
		if err := ensureResolver(io.Discard, d, "10.99.0.1"); err == nil {
			t.Errorf("domain %q accepted", d)
		}
	}
	if err := ensureResolver(io.Discard, "dev.example.com", "10.99.0.1; id"); err == nil {
		t.Error("a DNS server that is not an address accepted")
	}
}

func TestLocalPeerIsFoundByKey(t *testing.T) {
	ctx := context.Background()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	s := &vpn.Server{Kube: fake.NewClientset(), Namespace: "sys", CIDR: "10.99.0.0/24"}
	if _, err := s.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	priv, pub, _ := vpn.NewKey()
	if _, _, err := s.AddPeer(ctx, "alice", "invited by bob", pub, false, false); err != nil {
		t.Fatal(err)
	}
	path, err := tunnelConfigPath("dev")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := localPeer(ctx, s, "dev"); err == nil {
		t.Error("found a peer with no config")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("[Interface]\nPrivateKey = "+priv+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if name, err := localPeer(ctx, s, "dev"); err != nil || name != "alice" {
		t.Fatalf("localPeer = %q, %v; want alice", name, err)
	}
	if err := s.RemovePeer(ctx, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := localPeer(ctx, s, "dev"); err == nil {
		t.Error("found a removed peer")
	}
}

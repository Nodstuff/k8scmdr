package vpn

import (
	"context"
	"net/netip"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestPeersAndConfigs(t *testing.T) {
	ctx := context.Background()
	k := fake.NewClientset(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name: "vpn-0", Namespace: "sys", Labels: map[string]string{"app.kubernetes.io/name": "k8scmdr-vpn"},
	}})
	s := &Server{Kube: k, Namespace: "sys", CIDR: "10.99.0.0/29"}

	if _, _, err := s.AddPeer(ctx, "a", "me", "x"); err == nil || !strings.Contains(err.Error(), "not set up") {
		t.Fatalf("AddPeer before Ensure: %v", err)
	}
	pub, err := s.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := s.Ensure(ctx); again != pub {
		t.Fatal("Ensure changed the server key")
	}

	_, ka, _ := NewKey()
	_, kb, _ := NewKey()
	a, spub, err := s.AddPeer(ctx, "a", "me", ka)
	if err != nil || a.Address != "10.99.0.2" || spub != pub {
		t.Fatalf("a = %+v, %v", a, err)
	}
	b, _, _ := s.AddPeer(ctx, "b", "you", kb)
	if b.Address != "10.99.0.3" {
		t.Fatalf("b = %+v", b)
	}
	// Re-joining under the same name keeps the address.
	_, ka2, _ := NewKey()
	if a2, _, _ := s.AddPeer(ctx, "a", "me", ka2); a2.Address != "10.99.0.2" {
		t.Fatalf("rejoin moved a to %s", a2.Address)
	}
	if _, _, err := s.AddPeer(ctx, "c", "", kb); err == nil {
		t.Fatal("reused key accepted")
	}

	sec, _ := k.CoreV1().Secrets("sys").Get(ctx, SecretName, metav1.GetOptions{})
	conf := string(sec.Data["wg0.conf"])
	for _, want := range []string{"Address = 10.99.0.1/29", "ListenPort = 51820", "PublicKey = " + ka2, "AllowedIPs = 10.99.0.3/32",
		"iptables -t nat -A POSTROUTING -s 10.99.0.0/29 -o eth0 -j MASQUERADE"} {
		if !strings.Contains(conf, want) {
			t.Errorf("wg0.conf lacks %q:\n%s", want, conf)
		}
	}
	if strings.Contains(conf, ka+"\n") {
		t.Error("wg0.conf still has a's old key")
	}
	pod, _ := k.CoreV1().Pods("sys").Get(ctx, "vpn-0", metav1.GetOptions{})
	if pod.Annotations["k8scmdr.dev/peers-changed"] == "" {
		t.Error("pod not nudged")
	}

	// /29: .2 to .6 are usable; .7 is broadcast.
	for _, n := range []string{"c", "d", "e"} {
		_, kn, _ := NewKey()
		if _, _, err := s.AddPeer(ctx, n, "", kn); err != nil {
			t.Fatal(n, err)
		}
	}
	_, kf, _ := NewKey()
	if _, _, err := s.AddPeer(ctx, "f", "", kf); err == nil || !strings.Contains(err.Error(), "no addresses left") {
		t.Fatalf("full network: %v", err)
	}

	if err := s.RemovePeer(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	peers, _, _ := s.Peers(ctx)
	if len(peers) != 4 || peers[0].Name != "a" {
		t.Fatalf("peers = %+v", peers)
	}

	srv, _ := s.ServerAddress()
	cc := ClientConfig("PRIV", a, pub, "nlb.example:51820", srv, []string{"172.20.0.0/16"})
	for _, want := range []string{"Address = 10.99.0.2/32", "Endpoint = nlb.example:51820", "AllowedIPs = 10.99.0.1/32, 172.20.0.0/16"} {
		if !strings.Contains(cc, want) {
			t.Errorf("client config lacks %q:\n%s", want, cc)
		}
	}
}

func TestKeys(t *testing.T) {
	priv, pub, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := PublicKey(priv); got != pub || len(pub) != 44 {
		t.Fatalf("pub %q vs %q", got, pub)
	}
	if _, err := (&Server{CIDR: "10.0.0.0/30"}).ServerAddress(); err == nil {
		t.Error("/30 accepted")
	}
	if a, _ := (&Server{CIDR: "10.99.0.7/24"}).ServerAddress(); a != netip.MustParsePrefix("10.99.0.1/24") {
		t.Errorf("server address %s", a)
	}
}

func TestConfigPrivateKey(t *testing.T) {
	conf := ClientConfig("PRIVKEY=", Peer{Name: "a", Address: "10.99.0.2"}, "PUB", "e:1", netip.MustParsePrefix("10.99.0.1/24"), nil)
	if got := ConfigPrivateKey(conf); got != "PRIVKEY=" {
		t.Fatalf("got %q", got)
	}
	if ConfigPrivateKey("") != "" {
		t.Fatal("empty config gave a key")
	}
}

func TestWithDNS(t *testing.T) {
	conf := ClientConfig("priv", Peer{Name: "ci", Address: "10.99.0.9"}, "pub", "lb:51820", netip.MustParsePrefix("10.99.0.1/24"), []string{"172.20.0.0/16"})
	got := WithDNS(conf, "10.99.0.1")
	if !strings.Contains(got, "Address = 10.99.0.9/32\nDNS = 10.99.0.1\n\n[Peer]") {
		t.Fatalf("no DNS line in the interface section:\n%s", got)
	}
}

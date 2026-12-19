package vpn

import (
	"context"
	"encoding/json"
	"net/netip"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestPeersAndConfigs(t *testing.T) {
	ctx := context.Background()
	k := fake.NewClientset(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name: "vpn-0", Namespace: "sys", Labels: map[string]string{"app.kubernetes.io/name": "k8scmdr-vpn"},
	}})
	s := &Server{Kube: k, Namespace: "sys", CIDR: "10.99.0.0/28"}

	if _, _, err := s.AddPeer(ctx, "a", "me", "x", false, false); err == nil || !strings.Contains(err.Error(), "not set up") {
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
	a, spub, err := s.AddPeer(ctx, "a", "me", ka, false, false)
	if err != nil || a.Address != "10.99.0.2" || spub != pub {
		t.Fatalf("a = %+v, %v", a, err)
	}
	b, _, _ := s.AddPeer(ctx, "b", "you", kb, false, false)
	if b.Address != "10.99.0.3" {
		t.Fatalf("b = %+v", b)
	}
	// Re-joining under the same name keeps the address.
	_, ka2, _ := NewKey()
	if _, _, err := s.AddPeer(ctx, "a", "me", ka2, false, false); err == nil || !strings.Contains(err.Error(), "--replace") {
		t.Fatalf("a new key for peer a without replace: %v", err)
	}
	if again, _, err := s.AddPeer(ctx, "a", "me", ka, false, false); err != nil || again.Address != "10.99.0.2" {
		t.Fatalf("re-adding a with its own key: %+v, %v", again, err)
	}
	if a2, _, err := s.AddPeer(ctx, "a", "me", ka2, false, true); err != nil || a2.Address != "10.99.0.2" {
		t.Fatalf("rejoin moved a to %s", a2.Address)
	}
	if _, _, err := s.AddPeer(ctx, "c", "", kb, false, false); err == nil {
		t.Fatal("reused key accepted")
	}

	sec, _ := k.CoreV1().Secrets("sys").Get(ctx, SecretName, metav1.GetOptions{})
	conf := string(sec.Data["wg0.conf"])
	for _, want := range []string{"Address = 10.99.0.1/28", "ListenPort = 51820", "PublicKey = " + ka2, "AllowedIPs = 10.99.0.3/32",
		"iptables -t nat -A POSTROUTING -s 10.99.0.0/28 -o eth0 -j MASQUERADE"} {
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

	// /28: full peers get .2 to .7; limited ones have the upper half.
	for _, n := range []string{"c", "d", "e", "g"} {
		_, kn, _ := NewKey()
		if _, _, err := s.AddPeer(ctx, n, "", kn, false, false); err != nil {
			t.Fatal(n, err)
		}
	}
	_, kf, _ := NewKey()
	if _, _, err := s.AddPeer(ctx, "f", "", kf, false, false); err == nil || !strings.Contains(err.Error(), "no addresses left") {
		t.Fatalf("full network: %v", err)
	}

	if err := s.RemovePeer(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	peers, _, _ := s.Peers(ctx)
	if len(peers) != 5 || peers[0].Name != "a" {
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

func TestLimitedPeers(t *testing.T) {
	ctx := context.Background()
	k := fake.NewClientset()
	s := &Server{Kube: k, Namespace: "sys", CIDR: "10.99.0.0/24", Gateway: "172.20.0.9"}
	if _, err := s.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	secret := func() map[string][]byte {
		sec, err := k.CoreV1().Secrets("sys").Get(ctx, SecretName, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return sec.Data
	}
	_, full, _ := NewKey()
	_, lim, _ := NewKey()
	if p, _, err := s.AddPeer(ctx, "alice", "", full, false, false); err != nil || p.Address != "10.99.0.2" {
		t.Fatalf("full peer = %+v, %v", p, err)
	}
	var old []Peer
	if err := json.Unmarshal(secret()["peers.json"], &old); err != nil {
		t.Fatalf("with no limited peer an older k8scmdr must still read peers.json: %v", err)
	}

	// vpn invite's Server does not know the gateway unless it looked it up.
	s2 := &Server{Kube: k, Namespace: "sys", CIDR: "10.99.0.0/24"}
	if p, _, err := s2.AddPeer(ctx, "bob", "", lim, true, false); err != nil || p.Address != "10.99.0.128" {
		t.Fatalf("limited peer = %+v, %v", p, err)
	}
	if err := json.Unmarshal(secret()["peers.json"], &old); err == nil {
		t.Error("an older k8scmdr can read peers.json, and would rewrite wg0.conf without the limits")
	}
	// The whole line: a missing or reordered rule opens the cluster.
	want := "PreUp = " + strings.Join([]string{
		"iptables -N LIMITED",
		"iptables -A LIMITED -d 10.99.0.1 -p udp --dport 53 -j ACCEPT",
		"iptables -A LIMITED -d 10.99.0.1 -p tcp --dport 53 -j ACCEPT",
		"iptables -A LIMITED -d 172.20.0.9 -p tcp --dport 443 -j ACCEPT",
		"iptables -A LIMITED -j DROP",
		"iptables -I INPUT -i wg0 -s 10.99.0.128/25 -j LIMITED",
		"iptables -I FORWARD -i wg0 -s 10.99.0.128/25 -j LIMITED",
	}, " && ") + "\n"
	if conf := string(secret()["wg0.conf"]); !strings.Contains(conf, want) {
		t.Errorf("wg0.conf lacks %q:\n%s", want, conf)
	}
	if _, _, err := s.AddPeer(ctx, "bob", "", lim, false, false); err == nil {
		t.Error("re-inviting a limited peer gave it full access")
	}
	peers, _, err := s.Peers(ctx)
	if err != nil || len(peers) != 2 {
		t.Fatalf("peers = %+v, %v", peers, err)
	}

	s.Gateway = "1.2.3.4; reboot"
	if _, err := s.Ensure(ctx); err == nil {
		t.Error("a gateway that is not an address reached the server's shell")
	}
}

func TestLimitsEnforced(t *testing.T) {
	ready := appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1}
	for _, c := range []struct {
		name, gateway, running string
		status                 appsv1.DeploymentStatus
		ok                     bool
	}{
		{"enforced", "172.20.0.9", "3-172.20.0.9", ready, true},
		{"older server", "172.20.0.9", "2", ready, false},
		{"another gateway address", "172.20.0.9", "3-172.20.0.8", ready, false},
		{"still restarting", "172.20.0.9", "3-172.20.0.9", appsv1.DeploymentStatus{Replicas: 1}, false},
		{"no gateway", "", "3", ready, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: ServiceName, Namespace: "sys"}, Status: c.status}
			d.Spec.Template.Annotations = map[string]string{InterfaceAnnotation: c.running}
			s := &Server{Kube: fake.NewClientset(d), Namespace: "sys", CIDR: "10.99.0.0/24", Gateway: c.gateway}
			if err := s.LimitsEnforced(context.Background()); (err == nil) != c.ok {
				t.Errorf("err = %v, want ok=%t", err, c.ok)
			}
		})
	}
}

func TestPeerFieldsCannotAddConfigLines(t *testing.T) {
	ctx := context.Background()
	_, key, _ := NewKey()
	for _, c := range []struct{ name, owner string }{
		{"a\n[Interface]\nPostUp = id", "me"},
		{"Alice", "me"},
		{"a", "me\nPostUp = id"},
	} {
		s := &Server{Kube: fake.NewClientset(), Namespace: "sys", CIDR: "10.99.0.0/24"}
		if _, err := s.Ensure(ctx); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.AddPeer(ctx, c.name, c.owner, key, false, false); err == nil {
			t.Errorf("AddPeer(%q, %q) accepted", c.name, c.owner)
		}
	}

	// peers.json is in a Secret anyone with write access to it can edit.
	for _, bad := range []Peer{
		{Name: "a\nPostUp = id", PublicKey: key, Address: "10.99.0.2"},
		{Name: "a", Owner: "x\rPostUp = id", PublicKey: key, Address: "10.99.0.2"},
		{Name: "a", PublicKey: key + "\nPostUp = id", Address: "10.99.0.2"},
		{Name: "a", PublicKey: key, Address: "10.99.0.2/32\nPostUp = id"},
	} {
		peers, _ := json.Marshal([]Peer{bad})
		sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: SecretName, Namespace: "sys"}, Data: map[string][]byte{"peers.json": peers}}
		s := &Server{Kube: fake.NewClientset(sec), Namespace: "sys", CIDR: "10.99.0.0/24"}
		if _, err := s.Ensure(ctx); err == nil {
			t.Errorf("wg0.conf rendered with peer %+v", bad)
		}
	}
}

func TestLegacyPeerNameCanRejoin(t *testing.T) {
	ctx := context.Background()
	_, key, _ := NewKey()
	peers, _ := json.Marshal([]Peer{{Name: "Alice", PublicKey: key, Address: "10.99.0.2"}})
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: SecretName, Namespace: "sys"}, Data: map[string][]byte{"peers.json": peers}}
	s := &Server{Kube: fake.NewClientset(sec), Namespace: "sys", CIDR: "10.99.0.0/24"}
	if _, err := s.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if p, _, err := s.AddPeer(ctx, "Alice", "me", key, false, false); err != nil || p.Address != "10.99.0.2" {
		t.Errorf("re-join as Alice = %+v, %v", p, err)
	}
	_, other, _ := NewKey()
	if _, _, err := s.AddPeer(ctx, "Bob", "me", other, false, false); err == nil || !strings.Contains(err.Error(), "--name") {
		t.Errorf("new peer Bob: err = %v, want a DNS label error naming --name", err)
	}
}

func TestCheckNetworks(t *testing.T) {
	for _, c := range []struct {
		client, vpc string
		ok          bool
	}{
		{"10.99.0.0/24", "10.60.0.0/16", true},
		{"10.60.5.0/24", "10.60.0.0/16", false},
		{"10.0.0.0/8", "10.60.0.0/16", false},
		{"10.100.3.0/24", "192.168.0.0/16", false},
		{"172.20.0.0/24", "192.168.0.0/16", false},
		{"nonsense", "10.60.0.0/16", false},
	} {
		if err := CheckNetworks(c.client, c.vpc); (err == nil) != c.ok {
			t.Errorf("CheckNetworks(%s, %s) = %v, want ok=%t", c.client, c.vpc, err, c.ok)
		}
	}
}

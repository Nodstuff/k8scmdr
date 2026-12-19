// Package vpn manages a cluster's WireGuard server: its key, its peers and
// the configs for both ends. The server runs in the platform chart; this
// package owns the Secret it reads, so peers are never Helm's to overwrite.
package vpn

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"
	"unicode"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"
)

const (
	// SecretName holds the server key, the peers and the rendered wg0.conf.
	SecretName = "k8scmdr-wireguard"
	// ServiceName is the UDP LoadBalancer Service in front of the server.
	ServiceName = "k8scmdr-vpn"
	// ListenPort is the server's port inside the pod.
	ListenPort = 51820
	// MTU is the tunnel's, WireGuard's usual: 1500 less its overhead.
	MTU = 1420
	// interfaceVersion changes whenever the server's [Interface] settings
	// do; the pod restarts to apply them (wg syncconf only reloads peers).
	interfaceVersion = "3"
	podSelector      = "app.kubernetes.io/name=k8scmdr-vpn"
	// gatewayKey is the Secret's key for Server.Gateway.
	gatewayKey = "gateway"
	// DefaultClientCIDR is the client network when spec.vpn.clientCIDR is
	// empty.
	DefaultClientCIDR = "10.99.0.0/24"
)

// eksServiceNetworks are the service networks EKS picks from when a cluster
// does not set one, as k8scmdr's clusters do not.
var eksServiceNetworks = []netip.Prefix{netip.MustParsePrefix("10.100.0.0/16"), netip.MustParsePrefix("172.20.0.0/16")}

// CheckNetworks refuses a client network that overlaps the VPC or either
// network EKS may give the cluster's services: replies to such an address
// would not come back through the tunnel.
func CheckNetworks(client, vpc string) error {
	c, err := netip.ParsePrefix(client)
	if err != nil {
		return fmt.Errorf("vpn.clientCIDR %q: %w", client, err)
	}
	v, err := netip.ParsePrefix(vpc)
	if err != nil {
		return fmt.Errorf("network.cidr %q: %w", vpc, err)
	}
	if c.Overlaps(v) {
		return fmt.Errorf("vpn.clientCIDR %s overlaps the VPC's %s; choose a range outside it", client, vpc)
	}
	for _, n := range eksServiceNetworks {
		if c.Overlaps(n) {
			return fmt.Errorf("vpn.clientCIDR %s overlaps %s, which EKS may give the cluster's services; choose a range outside it", client, n)
		}
	}
	return nil
}

// Peer is one laptop. Only its public key is kept; the private key never
// leaves the machine that joined.
type Peer struct {
	Name      string    `json:"name"`
	PublicKey string    `json:"publicKey"`
	Address   string    `json:"address"`
	Owner     string    `json:"owner,omitempty"`
	Added     time.Time `json:"added"`
}

// Server is one cluster's WireGuard server state, in Namespace.
type Server struct {
	Kube      kubernetes.Interface
	Namespace string
	// CIDR is the client network, such as 10.99.0.0/24. The server is its
	// first address.
	CIDR string
	// Gateway is the gateway's ClusterIP, the one address limited peers
	// reach besides the tunnel's DNS. Ensure records it. Empty: no gateway
	// yet, and limited peers reach only DNS.
	Gateway string
}

type state struct {
	privateKey string
	gateway    string
	peers      []Peer
}

// limitedPeers is peers.json once a limited peer exists. It is an object,
// not the plain list, so a k8scmdr that predates limits fails to read it
// instead of rewriting the server's config without them.
type limitedPeers struct {
	Peers []Peer `json:"peers"`
}

// NewKey returns a WireGuard private key and its public key, base64.
func NewKey() (priv, pub string, err error) {
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	return base64.StdEncoding.EncodeToString(k.Bytes()),
		base64.StdEncoding.EncodeToString(k.PublicKey().Bytes()), nil
}

// PublicKey derives a private key's public key.
func PublicKey(priv string) (string, error) {
	b, err := base64.StdEncoding.DecodeString(priv)
	if err != nil {
		return "", err
	}
	k, err := ecdh.X25519().NewPrivateKey(b)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(k.PublicKey().Bytes()), nil
}

func (s *Server) prefix() (netip.Prefix, error) {
	p, err := netip.ParsePrefix(s.CIDR)
	if err != nil {
		return p, fmt.Errorf("vpn client CIDR %q: %w", s.CIDR, err)
	}
	if !p.Addr().Is4() || p.Bits() > 29 {
		return p, fmt.Errorf("vpn client CIDR %q: want an IPv4 network of /29 or larger", s.CIDR)
	}
	return p.Masked(), nil
}

// ServerAddress is the server's tunnel address with the network's prefix
// length, such as 10.99.0.1/24. Clients use it for DNS.
func (s *Server) ServerAddress() (netip.Prefix, error) {
	p, err := s.prefix()
	if err != nil {
		return p, err
	}
	return netip.PrefixFrom(p.Addr().Next(), p.Bits()), nil
}

// limitedRange is the upper half of the client network. The server's
// firewall limits every address in it, so a peer's address alone says
// whether it is limited.
func (s *Server) limitedRange() (netip.Prefix, error) {
	p, err := s.prefix()
	if err != nil {
		return p, err
	}
	a := p.Addr().As4()
	bit := p.Bits() // the first host bit, set in the upper half
	a[bit/8] |= 0x80 >> (bit % 8)
	return netip.PrefixFrom(netip.AddrFrom4(a), bit+1), nil
}

// Limited reports whether the server limits p to DNS and the gateway.
func (s *Server) Limited(p Peer) (bool, error) {
	r, err := s.limitedRange()
	if err != nil {
		return false, err
	}
	a, err := netip.ParseAddr(p.Address)
	if err != nil {
		return false, fmt.Errorf("peer %s: %w", p.Name, err)
	}
	return r.Contains(a), nil
}

// InterfaceVersion identifies the [Interface] settings Ensure writes,
// the gateway in the firewall included.
func (s *Server) InterfaceVersion() string {
	if s.Gateway == "" {
		return interfaceVersion
	}
	return interfaceVersion + "-" + s.Gateway
}

// LimitsEnforced returns an error unless the running server limits the
// limited range and lets it reach s.Gateway.
func (s *Server) LimitsEnforced(ctx context.Context) error {
	if s.Gateway == "" {
		return errors.New("the cluster has no gateway yet, so a limited peer would reach nothing")
	}
	d, err := s.Kube.AppsV1().Deployments(s.Namespace).Get(ctx, ServiceName, metav1.GetOptions{})
	if err != nil {
		return err
	}
	if d.Spec.Template.Annotations[InterfaceAnnotation] != s.InterfaceVersion() || !rolledOut(d) {
		return errors.New("the VPN server does not enforce peer limits yet; run `k8scmdr cluster bootstrap` for this cluster (it restarts the VPN)")
	}
	return nil
}

// Ensure creates the server key if there is none, records s.Gateway and
// rewrites wg0.conf. It returns the server's public key.
func (s *Server) Ensure(ctx context.Context) (string, error) {
	var pub string
	err := s.update(ctx, func(st *state) error {
		if st.privateKey == "" {
			priv, _, err := NewKey()
			if err != nil {
				return err
			}
			st.privateKey = priv
		}
		st.gateway = s.Gateway
		var err error
		pub, err = PublicKey(st.privateKey)
		return err
	})
	return pub, err
}

// AddPeer adds a peer. A peer with the same name and key keeps its address;
// one with the same name and another key is refused unless replace, which
// gives it the new key and keeps its address. A limited peer reaches only
// the tunnel's DNS and the gateway; see LimitsEnforced. It returns the peer
// and the server's public key.
func (s *Server) AddPeer(ctx context.Context, name, owner, publicKey string, limited, replace bool) (Peer, string, error) {
	for _, f := range []struct{ field, v string }{{"name", name}, {"owner", owner}} {
		if err := checkLine(f.field, f.v); err != nil {
			return Peer{}, "", err
		}
	}
	var (
		peer Peer
		pub  string
	)
	err := s.update(ctx, func(st *state) error {
		if st.privateKey == "" {
			return errors.New("the VPN is not set up on this cluster; add spec.vpn and run `cluster bootstrap`")
		}
		p, err := s.prefix()
		if err != nil {
			return err
		}
		peer = Peer{Name: name, PublicKey: publicKey, Owner: owner, Added: time.Now().UTC()}
		used := map[string]bool{}
		exists := false
		for _, q := range st.peers {
			if q.Name == name {
				exists = true
				was, err := s.Limited(q)
				if err != nil {
					return err
				}
				if was != limited {
					return fmt.Errorf("peer %s exists with limited=%t; remove it first to change that", name, was)
				}
				if q.PublicKey != publicKey && !replace {
					return fmt.Errorf("peer %s already exists with another key (%s, added %s); replacing its key stops the config that holds the old one from working. Pass --replace to do that, or choose another name",
						name, orDash(q.Owner), q.Added.Format(time.DateOnly))
				}
				peer.Address = q.Address
				continue
			}
			if q.PublicKey == publicKey {
				return fmt.Errorf("that key is already peer %s", q.Name)
			}
			used[q.Address] = true
		}
		// Peers an earlier k8scmdr added under other names can still re-join.
		if errs := validation.IsDNS1123Label(name); !exists && len(errs) > 0 {
			return fmt.Errorf("peer name %q must be a DNS label (lowercase letters, digits and '-', at most 63 characters); choose another (for `vpn join`, pass --name NAME)", name)
		}
		if peer.Address == "" {
			// .1 is the server; hand out from .2.
			for a := p.Addr().Next().Next(); p.Contains(a); a = a.Next() {
				in, err := s.Limited(Peer{Name: name, Address: a.String()})
				if err != nil {
					return err
				}
				if in == limited && !used[a.String()] && a.Next().IsValid() && p.Contains(a.Next()) {
					peer.Address = a.String()
					break
				}
			}
			if peer.Address == "" {
				return fmt.Errorf("no addresses left in %s for a peer with limited=%t (each kind has half)", s.CIDR, limited)
			}
		}
		st.peers = slices.DeleteFunc(st.peers, func(q Peer) bool { return q.Name == name })
		st.peers = append(st.peers, peer)
		pub, err = PublicKey(st.privateKey)
		return err
	})
	if err != nil {
		return Peer{}, "", err
	}
	return peer, pub, s.nudge(ctx)
}

// RemovePeer removes a peer by name. Removing one that does not exist
// succeeds.
func (s *Server) RemovePeer(ctx context.Context, name string) error {
	if err := s.update(ctx, func(st *state) error {
		st.peers = slices.DeleteFunc(st.peers, func(q Peer) bool { return q.Name == name })
		return nil
	}); err != nil {
		return err
	}
	return s.nudge(ctx)
}

// Peers lists the peers, sorted by name, and the server's public key.
func (s *Server) Peers(ctx context.Context) ([]Peer, string, error) {
	sec, err := s.Kube.CoreV1().Secrets(s.Namespace).Get(ctx, SecretName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, "", errors.New("the VPN is not set up on this cluster; add spec.vpn and run `cluster bootstrap`")
	}
	if err != nil {
		return nil, "", err
	}
	st, err := decode(sec)
	if err != nil {
		return nil, "", err
	}
	pub, err := PublicKey(st.privateKey)
	return st.peers, pub, err
}

// Endpoint is the load balancer's host:port, once AWS has made it.
func (s *Server) Endpoint(ctx context.Context) (string, error) {
	svc, err := s.Kube.CoreV1().Services(s.Namespace).Get(ctx, ServiceName, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("vpn service: %w", err)
	}
	if len(svc.Spec.Ports) == 0 {
		return "", errors.New("vpn service has no port")
	}
	for _, in := range svc.Status.LoadBalancer.Ingress {
		host := in.Hostname
		if host == "" {
			host = in.IP
		}
		if host != "" {
			return fmt.Sprintf("%s:%d", host, svc.Spec.Ports[0].Port), nil
		}
	}
	return "", errors.New("the VPN load balancer has no address yet; AWS takes a minute or two")
}

// update reads the Secret, applies fn, renders wg0.conf and writes it back,
// retrying on conflicts.
func (s *Server) update(ctx context.Context, fn func(*state) error) error {
	secrets := s.Kube.CoreV1().Secrets(s.Namespace)
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		sec, err := secrets.Get(ctx, SecretName, metav1.GetOptions{})
		create := apierrors.IsNotFound(err)
		if create {
			sec = &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
				Name: SecretName, Namespace: s.Namespace,
				Labels: map[string]string{"app.kubernetes.io/managed-by": "k8scmdr"},
			}}
		} else if err != nil {
			return err
		}
		st, err := decode(sec)
		if err != nil {
			return err
		}
		if err := fn(&st); err != nil {
			return err
		}
		slices.SortFunc(st.peers, func(a, b Peer) int { return strings.Compare(a.Name, b.Name) })
		conf, err := s.serverConfig(st)
		if err != nil {
			return err
		}
		peers, err := s.encodePeers(st.peers)
		if err != nil {
			return err
		}
		sec.Data = map[string][]byte{"server.key": []byte(st.privateKey), "peers.json": peers, "wg0.conf": []byte(conf), gatewayKey: []byte(st.gateway)}
		if create {
			_, err = secrets.Create(ctx, sec, metav1.CreateOptions{})
		} else {
			_, err = secrets.Update(ctx, sec, metav1.UpdateOptions{})
		}
		return err
	})
}

func (s *Server) encodePeers(peers []Peer) ([]byte, error) {
	for _, p := range peers {
		limited, err := s.Limited(p)
		if err != nil {
			return nil, err
		}
		if limited {
			return json.MarshalIndent(limitedPeers{Peers: peers}, "", "  ")
		}
	}
	return json.MarshalIndent(peers, "", "  ")
}

func decode(sec *corev1.Secret) (state, error) {
	st := state{privateKey: string(sec.Data["server.key"]), gateway: string(sec.Data[gatewayKey])}
	if b := sec.Data["peers.json"]; len(b) > 0 {
		var err error
		if b[0] == '{' {
			var l limitedPeers
			err = json.Unmarshal(b, &l)
			st.peers = l.Peers
		} else {
			err = json.Unmarshal(b, &st.peers)
		}
		if err != nil {
			return st, fmt.Errorf("%s peers.json: %w", SecretName, err)
		}
	}
	return st, nil
}

// serverConfig is wg0.conf for the server: NAT the client network out of the
// pod, so replies from services come back through it.
func (s *Server) serverConfig(st state) (string, error) {
	addr, err := s.ServerAddress()
	if err != nil {
		return "", err
	}
	p, _ := s.prefix()
	// NAT the clients out of the pod, and clamp TCP to the tunnel's MTU:
	// the pod network is jumbo-framed, so without the clamp replies from
	// cluster services are sized for 9001 bytes and never get through.
	nat := fmt.Sprintf("iptables -t nat %%[1]s POSTROUTING -s %s -o eth0 -j MASQUERADE; "+
		"iptables -t mangle %%[1]s FORWARD -p tcp --tcp-flags SYN,RST SYN -j TCPMSS --clamp-mss-to-pmtu", p)
	limit, err := s.limitRules(addr.Addr(), st.gateway)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	// A fixed MTU: wg-quick would derive 8921 from the pod's eth0, and
	// tunnel packets that size are dropped on the internet.
	fmt.Fprintf(&b, "[Interface]\nAddress = %s\nListenPort = %d\nMTU = %d\nPrivateKey = %s\n", addr, ListenPort, MTU, st.privateKey)
	// PreUp, so the limits hold before the first packet, and a rule that
	// fails to load stops the server rather than leaving peers unlimited.
	fmt.Fprintf(&b, "PreUp = %s\n", limit)
	fmt.Fprintf(&b, "PostUp = %s\nPostDown = %s\n", fmt.Sprintf(nat, "-A"), fmt.Sprintf(nat, "-D"))
	for _, q := range st.peers {
		if err := q.checkRenderable(); err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "\n# %s (%s)\n[Peer]\nPublicKey = %s\nAllowedIPs = %s/32\n", q.Name, q.Owner, q.PublicKey, q.Address)
	}
	return b.String(), nil
}

// checkRenderable refuses a peer whose fields could add lines to wg0.conf,
// which wg-quick runs as root in the server's pod. Names are not held to
// DNS labels here, so peers an earlier k8scmdr added still load.
func (p Peer) checkRenderable() error {
	for _, f := range []struct{ field, v string }{{"name", p.Name}, {"owner", p.Owner}} {
		if err := checkLine(f.field, f.v); err != nil {
			return fmt.Errorf("%s peers.json: %w; remove the peer with `k8scmdr vpn remove`", SecretName, err)
		}
	}
	if k, err := base64.StdEncoding.DecodeString(p.PublicKey); err != nil || len(k) != 32 {
		return fmt.Errorf("%s peers.json: peer %q has no valid public key; remove it with `k8scmdr vpn remove`", SecretName, p.Name)
	}
	if _, err := netip.ParseAddr(p.Address); err != nil {
		return fmt.Errorf("%s peers.json: peer %q has no valid address; remove it with `k8scmdr vpn remove`", SecretName, p.Name)
	}
	return nil
}

func checkLine(field, v string) error {
	if strings.IndexFunc(v, unicode.IsControl) >= 0 {
		return fmt.Errorf("peer %s %q has a control character", field, v)
	}
	return nil
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// limitRules is the firewall for the limited range: the tunnel's DNS, the
// gateway's HTTPS, nothing else. WireGuard drops packets whose source is not
// the sending peer's own address, so a source range identifies its peers.
func (s *Server) limitRules(server netip.Addr, gateway string) (string, error) {
	r, err := s.limitedRange()
	if err != nil {
		return "", err
	}
	rules := []string{
		"iptables -N LIMITED",
		fmt.Sprintf("iptables -A LIMITED -d %s -p udp --dport 53 -j ACCEPT", server),
		fmt.Sprintf("iptables -A LIMITED -d %s -p tcp --dport 53 -j ACCEPT", server),
	}
	if gateway != "" {
		// The value ends up in a root shell, so only an address gets in.
		gw, err := netip.ParseAddr(gateway)
		if err != nil {
			return "", fmt.Errorf("gateway address: %w", err)
		}
		rules = append(rules, fmt.Sprintf("iptables -A LIMITED -d %s -p tcp --dport 443 -j ACCEPT", gw))
	}
	rules = append(rules, "iptables -A LIMITED -j DROP",
		fmt.Sprintf("iptables -I INPUT -i wg0 -s %s -j LIMITED", r),
		fmt.Sprintf("iptables -I FORWARD -i wg0 -s %s -j LIMITED", r))
	return strings.Join(rules, " && "), nil
}

// ClientConfig is a WireGuard config for one peer. routes are the networks
// sent through the tunnel besides the server itself: the service network.
func ClientConfig(privateKey string, peer Peer, serverPub, endpoint string, server netip.Prefix, routes []string) string {
	allowed := append([]string{netip.PrefixFrom(server.Addr(), 32).String()}, routes...)
	return fmt.Sprintf(`[Interface]
# %s
PrivateKey = %s
Address = %s/32

[Peer]
PublicKey = %s
Endpoint = %s
AllowedIPs = %s
PersistentKeepalive = 25
`, peer.Name, privateKey, peer.Address, serverPub, endpoint, strings.Join(allowed, ", "))
}

// nudge annotates the server pod so the kubelet refreshes the mounted
// Secret now, not on its next sync about a minute later.
func (s *Server) nudge(ctx context.Context) error {
	pods, err := s.Kube.CoreV1().Pods(s.Namespace).List(ctx, metav1.ListOptions{LabelSelector: podSelector})
	if err != nil {
		return err
	}
	patch := fmt.Sprintf(`{"metadata":{"annotations":{"k8scmdr.dev/peers-changed":%q}}}`, time.Now().UTC().Format(time.RFC3339Nano))
	for _, p := range pods.Items {
		if _, err := s.Kube.CoreV1().Pods(s.Namespace).Patch(ctx, p.Name, types.MergePatchType, []byte(patch), metav1.PatchOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

// ServiceRoutes is the cluster's service network, which holds the gateway
// and DNS. EKS does not publish it in the API, so it is the /16 around the
// kubernetes Service, as EKS allocates it (10.100.0.0/16 or 172.20.0.0/16).
func ServiceRoutes(ctx context.Context, k kubernetes.Interface) ([]string, error) {
	ip, err := APIServiceIP(ctx, k)
	if err != nil {
		return nil, err
	}
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return nil, fmt.Errorf("kubernetes service IP %q: %w", ip, err)
	}
	p, err := a.Prefix(16)
	if err != nil {
		return nil, err
	}
	return []string{p.String()}, nil
}

// APIServiceIP is the kubernetes Service's ClusterIP: the API server's
// address inside the cluster, and through the VPN.
func APIServiceIP(ctx context.Context, k kubernetes.Interface) (string, error) {
	svc, err := k.CoreV1().Services("default").Get(ctx, "kubernetes", metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	return svc.Spec.ClusterIP, nil
}

// ConfigPrivateKey returns the PrivateKey from a WireGuard config, or "".
func ConfigPrivateKey(conf string) string {
	for _, line := range strings.Split(conf, "\n") {
		k, v, ok := strings.Cut(line, "=")
		if ok && strings.TrimSpace(k) == "PrivateKey" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// InterfaceAnnotation on the Deployment's pod template records which
// interface settings the running pod has.
const InterfaceAnnotation = "k8scmdr.dev/vpn-interface"

// ApplyInterface restarts the server when its pod predates the current
// interface settings (s.InterfaceVersion), and waits until it runs again.
// The Deployment carries the same annotation in the platform chart, so the
// chart's next upgrade does not restart it a second time. If this machine
// reaches the API through the tunnel, the connection drops while the pod
// restarts; the wait rides that out.
func (s *Server) ApplyInterface(ctx context.Context) (bool, error) {
	deps := s.Kube.AppsV1().Deployments(s.Namespace)
	d, err := deps.Get(ctx, ServiceName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil // first install: the chart creates it with the annotation
	}
	if err != nil {
		return false, err
	}
	if d.Spec.Template.Annotations[InterfaceAnnotation] == s.InterfaceVersion() {
		return false, nil
	}
	patch := fmt.Sprintf(`{"spec":{"template":{"metadata":{"annotations":{%q:%q}}}}}`, InterfaceAnnotation, s.InterfaceVersion())
	if _, err := deps.Patch(ctx, ServiceName, types.MergePatchType, []byte(patch), metav1.PatchOptions{}); err != nil {
		return false, err
	}
	err = wait.PollUntilContextTimeout(ctx, 3*time.Second, 4*time.Minute, false, func(ctx context.Context) (bool, error) {
		d, err := deps.Get(ctx, ServiceName, metav1.GetOptions{})
		if err != nil {
			return false, nil // the tunnel may be down while the pod restarts
		}
		return rolledOut(d), nil
	})
	return true, err
}

func rolledOut(d *appsv1.Deployment) bool {
	st := d.Status
	return d.Generation <= st.ObservedGeneration && st.UpdatedReplicas == st.Replicas && st.ReadyReplicas == st.Replicas && st.Replicas > 0
}

// WithDNS adds a DNS line to a ClientConfig, so wg-quick sends every lookup
// through the tunnel.
func WithDNS(conf, server string) string {
	return strings.Replace(conf, "\n\n[Peer]", "\nDNS = "+server+"\n\n[Peer]", 1)
}

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/cluster"
	"github.com/Nodstuff/k8scmdr/internal/config"
	"github.com/Nodstuff/k8scmdr/internal/infra"
	"github.com/Nodstuff/k8scmdr/internal/kube"
	"github.com/Nodstuff/k8scmdr/internal/platform"
	"github.com/Nodstuff/k8scmdr/internal/vpn"
)

func newVPN() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "vpn",
		Short: "Join a cluster's WireGuard VPN to reach sandboxes by their real names",
		Long: "A cluster with `vpn: {}` in its spec runs a WireGuard server. On the VPN,\n" +
			"this machine reaches sandboxes, the registry and the Kubernetes API by their\n" +
			"real names (https://<name>.<cluster>.<zone>), and the API's public endpoint\n" +
			"can stay closed. Only the cluster's traffic goes through the tunnel.",
	}
	cmd.AddCommand(newVPNJoin(), newVPNInvite(), newVPNCheck(), newVPNLs(), newVPNRemove())
	return cmd
}

// vpnRecord reads a cluster's record, which must have a VPN.
func vpnRecord(ctx context.Context, name string) (*v1alpha1.Cluster, error) {
	m, err := newManager(ctx, os.Stderr)
	if err != nil {
		return nil, err
	}
	c, err := m.Store.Get(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("cluster %s: %w", name, err)
	}
	if c.Spec.VPN == nil {
		return nil, fmt.Errorf("cluster %s has no VPN; add `vpn: {}` to its spec and run `k8scmdr cluster up -f`", name)
	}
	return c, nil
}

func clientCIDR(c *v1alpha1.Cluster) string {
	if c.Spec.VPN.ClientCIDR != "" {
		return c.Spec.VPN.ClientCIDR
	}
	return vpn.DefaultClientCIDR
}

// vpnServer connects to a cluster's VPN state and returns its sandbox domain.
func vpnServer(ctx context.Context, name string) (*vpn.Server, kubernetes.Interface, string, error) {
	c, err := vpnRecord(ctx, name)
	if err != nil {
		return nil, nil, "", err
	}
	kc, err := kubeconfigPath(name)
	if err != nil {
		return nil, nil, "", err
	}
	cfg, err := kube.RESTConfig(kc)
	if err != nil {
		return nil, nil, "", err
	}
	k, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, nil, "", err
	}
	return &vpn.Server{Kube: k, Namespace: platform.Namespace, CIDR: clientCIDR(c)}, k, c.Name + "." + c.Spec.DNS.Zone, nil
}

// tunnelConfigPath is where join keeps cluster's WireGuard config, and where
// k8scmdr looks for the tunnel. The WireGuard app names the tunnel after the
// file.
func tunnelConfigPath(cluster string) (string, error) {
	dir, err := config.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "wireguard", "k8scmdr-"+cluster+".conf"), nil
}

var nonLabel = regexp.MustCompile(`[^a-z0-9-]+`)

// defaultPeerName is <user>-<host>, such as alice-laptop.
func defaultPeerName() string {
	u := "me"
	if cu, err := user.Current(); err == nil {
		u = cu.Username
	}
	h, _ := os.Hostname()
	return peerLabel(u, h)
}

// peerLabel makes a DNS label of <user>-<host>, which AddPeer requires.
func peerLabel(user, host string) string {
	host, _, _ = strings.Cut(host, ".")
	n := strings.Trim(nonLabel.ReplaceAllString(strings.ToLower(user+"-"+host), "-"), "-")
	return strings.TrimRight(n[:min(len(n), 63)], "-")
}

func newVPNJoin() *cobra.Command {
	var (
		o          joinOpts
		wait       time.Duration
		keepPublic bool
	)
	cmd := &cobra.Command{
		Use:   "join CLUSTER",
		Short: "Connect this machine to a cluster's VPN",
		Long: "Adds this machine to the cluster's WireGuard server, sends the cluster's names\n" +
			"to the tunnel's DNS (asking for your password once), opens the tunnel in the\n" +
			"WireGuard app and waits until sandboxes answer. Running it again is safe: it\n" +
			"keeps your key and address and skips what is already done. A new key for a\n" +
			"peer name that exists needs --replace, as the config holding the old key\n" +
			"stops working.\n\n" +
			"Once the tunnel works it closes the API's public endpoint, so from then on\n" +
			"everyone reaches the cluster through the VPN (--keep-public-api leaves it\n" +
			"open). It needs the API, so the first machine joins while the endpoint is\n" +
			"still open.\n\n" +
			"After that, a machine joins with a config an admin made for it with\n" +
			"`vpn invite`: --config installs it the same way, without needing the API\n" +
			"first, so k8scmdr finds the tunnel.",
		Example: "  k8scmdr vpn join dev\n" +
			"  k8scmdr vpn join dev --config alice.conf   # with a config from `vpn invite`",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			o.cluster = args[0]
			join := vpnJoin
			if o.config != "" {
				join = adoptInvite
			}
			res, err := join(cmd.Context(), cmd.OutOrStdout(), o)
			if err != nil {
				return err
			}
			if wait <= 0 {
				return nil
			}
			if err := waitConnected(cmd.Context(), cmd.OutOrStdout(), o.cluster, res.domain, wait); err != nil {
				return err
			}
			// An invited machine leaves the endpoint as it is: closing it
			// is for whoever runs the cluster.
			if keepPublic || o.config != "" {
				return nil
			}
			m, err := newManager(cmd.Context(), cmd.OutOrStdout())
			if err != nil {
				return err
			}
			// Terraform's output is noise here unless it fails.
			var tfOut bytes.Buffer
			quietTerraform(m, &tfOut)
			if err := m.ClosePublicAPI(cmd.Context(), o.cluster); err != nil {
				_, _ = cmd.ErrOrStderr().Write(tfOut.Bytes())
				return err
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&o.config, "config", "", "a config file from vpn invite, to install instead of adding a peer")
	cmd.Flags().StringVar(&o.name, "name", "", "peer name (default <user>-<host>)")
	cmd.Flags().StringVarP(&o.out, "output", "o", "", "where to write the config (default ~/.config/k8scmdr/wireguard/k8scmdr-CLUSTER.conf)")
	cmd.Flags().BoolVar(&o.noOpen, "no-open", false, "do not open the config in the WireGuard app")
	cmd.Flags().BoolVar(&o.noDNS, "no-dns", false, "do not write /etc/resolver/<domain>")
	cmd.Flags().BoolVar(&keepPublic, "keep-public-api", false, "leave the cluster's public API endpoint open (others still have to join)")
	cmd.Flags().BoolVar(&o.reimport, "reimport", false, "open the config in the app even if it has not changed")
	cmd.Flags().BoolVar(&o.replace, "replace", false, "give an existing peer of the same name this machine's key; the config holding its old key stops working")
	cmd.Flags().DurationVar(&wait, "wait", 3*time.Minute, "how long to wait for the tunnel to work (0 to skip)")
	return cmd
}

type joinOpts struct {
	cluster, name, out, config string
	noOpen, noDNS, reimport    bool
	replace                    bool
}

type joinResult struct {
	domain string
}

func vpnJoin(ctx context.Context, w io.Writer, o joinOpts) (*joinResult, error) {
	s, k, domain, err := vpnServer(ctx, o.cluster)
	if err != nil {
		return nil, err
	}
	if o.name == "" {
		o.name = defaultPeerName()
	}
	owner := ""
	if u, err := user.Current(); err == nil {
		owner = u.Username
	}
	if o.out == "" {
		if o.out, err = tunnelConfigPath(o.cluster); err != nil {
			return nil, err
		}
	}

	// Keep the key from an earlier join, so the app's copy stays valid.
	old, _ := os.ReadFile(o.out)
	priv := vpn.ConfigPrivateKey(string(old))
	if priv == "" {
		if priv, _, err = vpn.NewKey(); err != nil {
			return nil, err
		}
	}
	pub, err := vpn.PublicKey(priv)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", o.out, err)
	}
	endpoint, err := waitEndpoint(ctx, s)
	if err != nil {
		return nil, err
	}
	routes, err := vpn.ServiceRoutes(ctx, k)
	if err != nil {
		return nil, err
	}
	peer, serverPub, err := s.AddPeer(ctx, o.name, owner, pub, false, o.replace)
	if err != nil {
		return nil, err
	}
	srv, err := s.ServerAddress()
	if err != nil {
		return nil, err
	}
	conf := vpn.ClientConfig(priv, peer, serverPub, endpoint, srv, routes)
	changed := conf != string(old)
	if changed {
		if err := os.MkdirAll(filepath.Dir(o.out), 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(o.out, []byte(conf), 0o600); err != nil {
			return nil, err
		}
	}
	fmt.Fprintf(w, "✓ %s is peer %s (%s) on %s\n", o.out, peer.Name, peer.Address, o.cluster)
	return &joinResult{domain: domain}, connectTunnel(w, o, domain, srv.Addr().String(), changed)
}

// adoptInvite installs a config from `vpn invite` where `vpn join` keeps
// its own, so k8scmdr finds the tunnel and the API behind it. Unlike a join
// it needs no API: the machine has none until the tunnel is up.
func adoptInvite(ctx context.Context, w io.Writer, o joinOpts) (*joinResult, error) {
	c, err := vpnRecord(ctx, o.cluster)
	if err != nil {
		return nil, err
	}
	conf, err := os.ReadFile(o.config)
	if err != nil {
		return nil, err
	}
	if vpn.ConfigPrivateKey(string(conf)) == "" {
		return nil, fmt.Errorf("%s is not a WireGuard config; ask an admin for one from `k8scmdr vpn invite %s NAME`", o.config, o.cluster)
	}
	srv, err := (&vpn.Server{CIDR: clientCIDR(c)}).ServerAddress()
	if err != nil {
		return nil, err
	}
	if o.out == "" {
		if o.out, err = tunnelConfigPath(o.cluster); err != nil {
			return nil, err
		}
	}
	old, _ := os.ReadFile(o.out)
	if mine := vpn.ConfigPrivateKey(string(old)); mine != "" && mine != vpn.ConfigPrivateKey(string(conf)) {
		return nil, fmt.Errorf("%s already holds this machine's own VPN config for %s; it needs no invite. Activate that tunnel, or delete the file and run this again", o.out, o.cluster)
	}
	changed := string(conf) != string(old)
	if changed {
		if err := os.MkdirAll(filepath.Dir(o.out), 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(o.out, conf, 0o600); err != nil {
			return nil, err
		}
	}
	if c.Annotations[cluster.AnnotationPublicAPI] == "closed" {
		dir, err := config.Dir()
		if err != nil {
			return nil, err
		}
		if err := kubeconfigs(dir).SetPublicClosed(o.cluster, true); err != nil {
			return nil, err
		}
	}
	fmt.Fprintf(w, "✓ installed %s as %s\n", o.config, o.out)
	domain := c.Name + "." + c.Spec.DNS.Zone
	return &joinResult{domain: domain}, connectTunnel(w, o, domain, srv.Addr().String(), changed)
}

// connectTunnel sends the cluster's names to the tunnel's DNS server and
// gets the config at o.out into the WireGuard app, or says how to bring it
// up on Linux.
func connectTunnel(w io.Writer, o joinOpts, domain, dnsServer string, changed bool) error {
	if !o.noDNS {
		if err := ensureResolver(w, domain, dnsServer); err != nil {
			return err
		}
	}
	switch {
	case o.noOpen:
	case runtime.GOOS != "darwin":
		fmt.Fprintf(w, "→ bring it up with: %s\n", wgQuickUp(o.out, o.cluster))
	case !changed && !o.reimport:
		fmt.Fprintf(w, "✓ tunnel unchanged (if it is not in the WireGuard app, run again with --reimport)\n")
		if _, err := tunnelAPI(o.cluster); err != nil {
			return startTunnel(w, strings.TrimSuffix(filepath.Base(o.out), ".conf"), 5*time.Second)
		}
	default:
		return openInWireGuard(w, o.out)
	}
	return nil
}

// wgInterface is what wg-quick accepts as an interface name, which it takes
// from the config file's name.
var wgInterface = regexp.MustCompile(`^[a-zA-Z0-9_=+.-]{1,15}$`)

// wgQuickUp is the command that brings the tunnel in conf up on Linux. A
// config whose name is too long for an interface is copied to a short name
// in /etc/wireguard, so conf stays where k8scmdr looks for the tunnel.
func wgQuickUp(conf, cluster string) string {
	if wgInterface.MatchString(strings.TrimSuffix(filepath.Base(conf), ".conf")) {
		return "sudo wg-quick up " + conf
	}
	iface := "k8s-" + cluster
	if len(iface) > 15 {
		sum := sha256.Sum256([]byte(cluster))
		iface = "k8s-" + cluster[:6] + "-" + hex.EncodeToString(sum[:2])
	}
	return fmt.Sprintf("sudo install -m 600 %s /etc/wireguard/%s.conf && sudo wg-quick up %s", conf, iface, iface)
}

const wireguardApp = "/Applications/WireGuard.app"

// openInWireGuard gets the config into the macOS WireGuard app, or opens the
// app's App Store page when it is missing. The app accepts files only from
// its own Import dialog (it refuses `open -a`), so this puts the path on the
// clipboard and shows the file, then starts the tunnel once it is imported.
func openInWireGuard(w io.Writer, conf string) error {
	if _, err := os.Stat(wireguardApp); err != nil {
		fmt.Fprintf(w, "→ the WireGuard app is not installed; opening it in the App Store.\n  Install it, then run this again.\n")
		return exec.Command("open", "macappstore://apps.apple.com/app/id1451685025").Run()
	}
	name := strings.TrimSuffix(filepath.Base(conf), ".conf")
	// The Import dialog hides ~/.config, so offer a copy in Downloads, the
	// dialog's usual folder, and delete it once the app has the tunnel: it
	// holds the private key.
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	staged := filepath.Join(home, "Downloads", filepath.Base(conf))
	data, err := os.ReadFile(conf)
	if err != nil {
		return err
	}
	if err := os.WriteFile(staged, data, 0o600); err != nil {
		return err
	}
	defer os.Remove(staged)
	_ = exec.Command("open", "-a", wireguardApp).Run()
	fmt.Fprintf(w, "→ import the tunnel into WireGuard (once):\n")
	fmt.Fprintf(w, "    WireGuard menu-bar icon → Import Tunnel(s) from File… → Downloads → %s\n", filepath.Base(staged))
	fmt.Fprintf(w, "    allow the VPN configuration when macOS asks\n")
	fmt.Fprintf(w, "  (the Downloads copy is deleted once WireGuard has it)\n")
	return startTunnel(w, name, 3*time.Minute)
}

// startTunnel waits for the app to register the tunnel as a macOS VPN
// service, then starts it, so nobody has to find the toggle.
func startTunnel(w io.Writer, name string, within time.Duration) error {
	if within > 10*time.Second {
		fmt.Fprintf(w, "… waiting for %s to appear in WireGuard\n", name)
	}
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		out, err := exec.Command("scutil", "--nc", "list").Output()
		if err == nil && strings.Contains(string(out), `"`+name+`"`) {
			if err := exec.Command("scutil", "--nc", "start", name).Run(); err != nil {
				fmt.Fprintf(w, "→ activate %s in the WireGuard app (%v)\n", name, err)
				return nil
			}
			fmt.Fprintf(w, "✓ started %s\n", name)
			return nil
		}
		time.Sleep(2 * time.Second)
	}
	fmt.Fprintf(w, "→ activate %s in the WireGuard app\n", name)
	return nil
}

// ensureResolver sends lookups under domain, and only those, to the tunnel's
// DNS server, through /etc/resolver. It needs root once per cluster.
//
// domain comes from the cluster's record in the state bucket and becomes a
// root-owned path, so it must be a DNS name and no shell sees it.
func ensureResolver(w io.Writer, domain, server string) error {
	if errs := validation.IsDNS1123Subdomain(domain); len(errs) > 0 {
		return fmt.Errorf("the cluster's domain %q is not a DNS name (%s); check spec.dns.zone in its record", domain, strings.Join(errs, "; "))
	}
	ip, err := netip.ParseAddr(server)
	if err != nil {
		return fmt.Errorf("the tunnel's DNS server %q: %w", server, err)
	}
	if runtime.GOOS != "darwin" {
		fmt.Fprintf(w, "→ point %s at DNS server %s (for example with systemd-resolved)\n", domain, ip)
		return nil
	}
	path := "/etc/resolver/" + domain
	want := "nameserver " + ip.String() + "\n"
	if b, err := os.ReadFile(path); err == nil && string(b) == want {
		fmt.Fprintf(w, "✓ %s already sends %s to the tunnel\n", path, domain)
		return nil
	}
	fmt.Fprintf(w, "→ writing %s so only %s goes to the tunnel's DNS (sudo asks for your password once)\n", path, domain)
	for _, args := range [][]string{{"mkdir", "-p", "/etc/resolver"}, {"tee", path}} {
		c := exec.Command("sudo", args...)
		c.Stdin, c.Stdout, c.Stderr = strings.NewReader(want), io.Discard, os.Stderr
		if err := c.Run(); err != nil {
			return fmt.Errorf("writing %s: %w (or run with --no-dns and add it yourself)", path, err)
		}
	}
	return nil
}

// waitConnected polls the API through the tunnel until it answers, so join
// ends with an answer rather than instructions. The API needs no gateway or
// sandbox, so this works on a cluster just made.
func waitConnected(ctx context.Context, w io.Writer, cluster, domain string, d time.Duration) error {
	fmt.Fprintf(w, "… waiting for the tunnel (Ctrl-C to stop waiting)\n")
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	for {
		if _, err := tunnelAPI(cluster); err == nil {
			fmt.Fprintf(w, "✓ connected: sandboxes are https://<name>.%s\n", domain)
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the tunnel is not working yet; activate it in the WireGuard app, then run `k8scmdr vpn check %s`", cluster)
		case <-time.After(2 * time.Second):
		}
	}
}

// probe asks the cluster's registry for /v2/: it is always routed and
// needs no sandbox to exist. HTTPS first; HTTP for a cluster without its
// certificate yet.
func probe(ctx context.Context, domain string) error {
	err := probeURL(ctx, "https://registry."+domain+"/v2/")
	if err != nil && probeURL(ctx, "http://registry."+domain+"/v2/") == nil {
		return nil
	}
	return err
}

func probeURL(ctx context.Context, url string) error {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("registry answered %s", resp.Status)
	}
	return nil
}

func newVPNCheck() *cobra.Command {
	return &cobra.Command{
		Use:   "check CLUSTER",
		Short: "Check this machine reaches the cluster over the VPN, step by step",
		Long: "Checks, in order, that the API answers through the tunnel, that this\n" +
			"machine's tunnel key is a peer's, that the VPN's load balancer has an address, that\n" +
			"/etc/resolver sends the cluster's names to the tunnel, and that the\n" +
			"registry answers by its real name. Each failure says how to fix it.",
		Example: "  k8scmdr vpn check dev",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			w := cmd.OutOrStdout()
			ok := true
			step := func(name string, err error, fix string) {
				if err == nil {
					fmt.Fprintf(w, "✓ %s\n", name)
					return
				}
				ok = false
				fmt.Fprintf(w, "✗ %s: %v\n  → %s\n", name, err, fix)
			}
			// First what this machine can tell alone: the rest asks the
			// API, which may be reachable only through the tunnel.
			api, err := tunnelAPI(args[0])
			step("the API answers through the tunnel ("+api+")", err, "activate the k8scmdr-"+args[0]+" tunnel in the WireGuard app; if it is active, check `k8scmdr vpn ls "+args[0]+"` from a machine that can reach the cluster")
			s, k, domain, err := vpnServer(ctx, args[0])
			if err != nil {
				if !ok {
					return errors.New("the VPN is not working from here, and the remaining checks need the API")
				}
				return err
			}
			srv, _ := s.ServerAddress()
			name, err := localPeer(ctx, s, args[0])
			label := "this machine is a peer"
			if name != "" {
				label += " (" + name + ")"
			}
			step(label, err, "run `k8scmdr vpn join "+args[0]+"`, or `vpn join "+args[0]+" --config FILE` with a config from `vpn invite`")
			_, err = s.Endpoint(ctx)
			step("the load balancer has an address", err, "wait a minute after the first bootstrap")
			b, err := os.ReadFile("/etc/resolver/" + domain)
			if err == nil && !strings.Contains(string(b), srv.Addr().String()) {
				err = fmt.Errorf("it says %q", strings.TrimSpace(string(b)))
			}
			step("/etc/resolver/"+domain+" points at "+srv.Addr().String(), err, "run `k8scmdr vpn join "+args[0]+"` again")
			// Sandbox names, the registry included, are routes on the
			// gateway, which comes with the first sandbox.
			if impl, err := platform.InstalledGateway(ctx, k); err == nil && impl == "" {
				fmt.Fprintf(w, "– no gateway yet: names under %s resolve once the first sandbox installs one\n", domain)
			} else {
				addrs, err := net.DefaultResolver.LookupHost(ctx, "registry."+domain)
				step("registry."+domain+" resolves "+strings.Join(addrs, ","), err, "activate the tunnel in the WireGuard app")
				step("https://registry."+domain+"/v2/ answers", probe(ctx, domain), "activate the tunnel in the WireGuard app; check `k8scmdr vpn ls "+args[0]+"`")
			}
			if !ok {
				return errors.New("the VPN is not working from here")
			}
			return nil
		},
	}
}

// localPeer names the peer holding the key in this machine's tunnel config,
// whatever name it joined or was invited under.
func localPeer(ctx context.Context, s *vpn.Server, cluster string) (string, error) {
	path, err := tunnelConfigPath(cluster)
	if err != nil {
		return "", err
	}
	conf, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	priv := vpn.ConfigPrivateKey(string(conf))
	if priv == "" {
		return "", fmt.Errorf("%s has no private key", path)
	}
	pub, err := vpn.PublicKey(priv)
	if err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	peers, _, err := s.Peers(ctx)
	if err != nil {
		return "", err
	}
	for _, p := range peers {
		if p.PublicKey == pub {
			return p.Name, nil
		}
	}
	return "", fmt.Errorf("no peer has the key in %s; it was removed or replaced", path)
}

// waitEndpoint waits up to three minutes for AWS to give the load balancer
// an address, which only matters right after the first bootstrap.
func waitEndpoint(ctx context.Context, s *vpn.Server) (string, error) {
	deadline := time.Now().Add(3 * time.Minute)
	for {
		ep, err := s.Endpoint(ctx)
		if err == nil {
			return ep, nil
		}
		if time.Now().After(deadline) {
			return "", err
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
}

func newVPNLs() *cobra.Command {
	return &cobra.Command{
		Use:   "ls CLUSTER",
		Short: "List the cluster's VPN peers and its endpoint",
		Long: "Prints the VPN's public endpoint (its load balancer's address and port),\n" +
			"then every peer: its name, tunnel address, whether it has full or limited\n" +
			"access (see `vpn invite --limited`), who added it and when.",
		Example: "  k8scmdr vpn ls dev",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, _, _, err := vpnServer(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			peers, _, err := s.Peers(cmd.Context())
			if err != nil {
				return err
			}
			ep, err := s.Endpoint(cmd.Context())
			if err != nil {
				ep = "pending: " + err.Error()
			}
			fmt.Fprintf(cmd.OutOrStdout(), "endpoint %s\n\n", ep)
			w := newTable(cmd.OutOrStdout())
			fmt.Fprintln(w, "NAME\tADDRESS\tACCESS\tOWNER\tADDED")
			for _, p := range peers {
				access := "full"
				if limited, err := s.Limited(p); err != nil {
					return err
				} else if limited {
					access = "limited"
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", p.Name, p.Address, access, orDash(p.Owner), p.Added.Format(time.DateOnly))
			}
			return w.Flush()
		},
	}
}

func newVPNRemove() *cobra.Command {
	return &cobra.Command{
		Use:   "remove CLUSTER PEER",
		Short: "Remove a peer; its config stops working at once",
		Long: "Removes PEER from the cluster's WireGuard server. Its config stops working\n" +
			"at once; the machine needs `vpn join` or a new `vpn invite` to come back.",
		Example: "  k8scmdr vpn remove dev alice",
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, _, _, err := vpnServer(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			peers, _, err := s.Peers(cmd.Context())
			if err != nil {
				return err
			}
			found := false
			for _, p := range peers {
				found = found || p.Name == args[1]
			}
			if !found {
				return errors.New("no peer " + args[1] + "; see `k8scmdr vpn ls " + args[0] + "`")
			}
			if err := s.RemovePeer(cmd.Context(), args[1]); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "removed %s\n", args[1])
			return nil
		},
	}
}

func newVPNInvite() *cobra.Command {
	var (
		out     string
		dns     bool
		limited bool
		replace bool
	)
	cmd := &cobra.Command{
		Use:   "invite CLUSTER PEER",
		Short: "Make a VPN peer for someone else, or for CI, and write its config",
		Long: `Adds peer PEER to the cluster's WireGuard server with a new key and writes
its config, for a colleague whose machine cannot reach the API yet (the
public endpoint closes once someone joins) or for a CI job. Hand the file
over as a secret: it holds the peer's private key. ` + "`vpn remove`" + ` revokes it.
If PEER exists, invite refuses unless --replace, which gives it the new key
and stops its old config.

The colleague, or the CI job, installs it with
` + "`k8scmdr vpn join CLUSTER --config PEER.conf`" + `, then runs
` + "`k8scmdr cluster kubeconfig CLUSTER`" + `. --dns is for a Linux machine or CI
runner: it sends all of its DNS through the tunnel, which answers the
cluster's names and forwards the rest.

--limited is for someone who only uses what the cluster serves: the server
lets the peer reach the tunnel's DNS and the gateway's HTTPS, and nothing
else, whatever its config says. The gateway serves the registry too, so set
spec.registry.pushAuth as well, or the peer can still replace images. A
limited peer cannot reach the API, so it imports PEER.conf into WireGuard
itself instead of running ` + "`vpn join`" + `.`,
		Example: "  k8scmdr vpn invite dev alice                 # writes alice.conf\n" +
			"  k8scmdr vpn invite dev ci --dns -o ci.conf   # for a CI runner\n" +
			"  k8scmdr vpn invite dev bob --limited         # only what the gateway serves",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cluster, name := args[0], args[1]
			s, k, domain, err := vpnServer(ctx, cluster)
			if err != nil {
				return err
			}
			if out == "" {
				out = name + ".conf"
			}
			if _, err := os.Stat(out); err == nil {
				return fmt.Errorf("%s exists; remove it or pass -o", out)
			}
			if limited {
				impl, err := platform.InstalledGateway(ctx, k)
				if err != nil {
					return err
				}
				if s.Gateway, err = platform.GatewayIP(ctx, k, impl); err != nil {
					return err
				}
				if err := s.LimitsEnforced(ctx); err != nil {
					return err
				}
			}
			priv, pub, err := vpn.NewKey()
			if err != nil {
				return err
			}
			endpoint, err := waitEndpoint(ctx, s)
			if err != nil {
				return err
			}
			routes, err := vpn.ServiceRoutes(ctx, k)
			if err != nil {
				return err
			}
			inviter := ""
			if u, err := user.Current(); err == nil {
				inviter = "invited by " + u.Username
			}
			peer, serverPub, err := s.AddPeer(ctx, name, inviter, pub, limited, replace)
			if err != nil {
				return err
			}
			srv, err := s.ServerAddress()
			if err != nil {
				return err
			}
			conf := vpn.ClientConfig(priv, peer, serverPub, endpoint, srv, routes)
			if dns {
				// Every lookup goes to the tunnel's DNS, which answers the
				// cluster's names and forwards the rest.
				conf = vpn.WithDNS(conf, srv.Addr().String())
			}
			if err := os.WriteFile(out, []byte(conf), 0o600); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "✓ %s is peer %s (%s) on %s; sandboxes are https://<name>.%s\n", out, peer.Name, peer.Address, cluster, domain)
			fmt.Fprintf(cmd.OutOrStdout(), "  it holds a private key: hand it over as a secret; `k8scmdr vpn remove %s %s` revokes it\n", cluster, name)
			if limited {
				fmt.Fprintf(cmd.OutOrStdout(), "  it reaches only DNS and the gateway; they import it into WireGuard and send %s to nameserver %s\n", domain, srv.Addr())
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "  they connect with: k8scmdr vpn join %s --config %s\n", cluster, filepath.Base(out))
			return nil
		},
	}
	cmd.Flags().StringVarP(&out, "output", "o", "", "where to write the config (default PEER.conf)")
	cmd.Flags().BoolVar(&limited, "limited", false, "let the peer reach only the tunnel's DNS and the gateway's HTTPS")
	cmd.Flags().BoolVar(&replace, "replace", false, "give an existing peer of the same name a new key; the config holding its old key stops working")
	cmd.Flags().BoolVar(&dns, "dns", false, "send all DNS through the tunnel (for Linux and CI; macOS uses /etc/resolver from vpn join)")
	return cmd
}

// quietTerraform sends m's Terraform output to w instead of the log.
func quietTerraform(m *cluster.Manager, w io.Writer) {
	next := m.NewRunner
	m.NewRunner = func(name string, b infra.Backend) infra.Runner {
		r := next(name, b)
		if t, ok := r.(*infra.TerraformRunner); ok {
			t.Log = w
		}
		return r
	}
}

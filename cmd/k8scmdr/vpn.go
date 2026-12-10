package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"k8s.io/client-go/kubernetes"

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
	}
	cmd.AddCommand(newVPNJoin(), newVPNInvite(), newVPNCheck(), newVPNLs(), newVPNRemove())
	return cmd
}

// vpnServer connects to a cluster's VPN state and returns its sandbox domain.
func vpnServer(ctx context.Context, name string) (*vpn.Server, kubernetes.Interface, string, error) {
	m, err := newManager(ctx, os.Stderr)
	if err != nil {
		return nil, nil, "", err
	}
	c, err := m.Store.Get(ctx, name)
	if err != nil {
		return nil, nil, "", fmt.Errorf("cluster %s: %w", name, err)
	}
	if c.Spec.VPN == nil {
		return nil, nil, "", fmt.Errorf("cluster %s has no VPN; add `vpn: {}` to its spec and run `k8scmdr cluster up -f`", name)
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
	cidr := c.Spec.VPN.ClientCIDR
	if cidr == "" {
		cidr = "10.99.0.0/24"
	}
	return &vpn.Server{Kube: k, Namespace: platform.Namespace, CIDR: cidr}, k, c.Name + "." + c.Spec.DNS.Zone, nil
}

var nonLabel = regexp.MustCompile(`[^a-z0-9-]+`)

// defaultPeerName is <user>-<host>, such as alice-laptop.
func defaultPeerName() string {
	u := "me"
	if cu, err := user.Current(); err == nil {
		u = cu.Username
	}
	h, _ := os.Hostname()
	h, _, _ = strings.Cut(h, ".")
	return strings.Trim(nonLabel.ReplaceAllString(strings.ToLower(u+"-"+h), "-"), "-")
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
			"keeps your key and address and skips what is already done.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			o.cluster = args[0]
			res, err := vpnJoin(cmd.Context(), cmd.OutOrStdout(), o)
			if err != nil {
				return err
			}
			if wait <= 0 {
				return nil
			}
			if err := waitConnected(cmd.Context(), cmd.OutOrStdout(), o.cluster, res.domain, wait); err != nil {
				return err
			}
			if keepPublic {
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
	cmd.Flags().StringVar(&o.name, "name", "", "peer name (default <user>-<host>)")
	cmd.Flags().StringVarP(&o.out, "output", "o", "", "where to write the config (default ~/.config/k8scmdr/wireguard/k8scmdr-CLUSTER.conf)")
	cmd.Flags().BoolVar(&o.noOpen, "no-open", false, "do not open the config in the WireGuard app")
	cmd.Flags().BoolVar(&o.noDNS, "no-dns", false, "do not write /etc/resolver/<domain>")
	cmd.Flags().BoolVar(&keepPublic, "keep-public-api", false, "leave the cluster's public API endpoint open (others still have to join)")
	cmd.Flags().BoolVar(&o.reimport, "reimport", false, "open the config in the app even if it has not changed")
	cmd.Flags().DurationVar(&wait, "wait", 3*time.Minute, "how long to wait for the tunnel to work (0 to skip)")
	return cmd
}

type joinOpts struct {
	cluster, name, out      string
	noOpen, noDNS, reimport bool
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
		dir, err := config.Dir()
		if err != nil {
			return nil, err
		}
		// The WireGuard app names the tunnel after the file.
		o.out = filepath.Join(dir, "wireguard", "k8scmdr-"+o.cluster+".conf")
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
	peer, serverPub, err := s.AddPeer(ctx, o.name, owner, pub)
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

	if !o.noDNS {
		if err := ensureResolver(w, domain, srv.Addr().String()); err != nil {
			return nil, err
		}
	}
	switch {
	case o.noOpen:
	case runtime.GOOS != "darwin":
		fmt.Fprintf(w, "→ bring it up with: sudo wg-quick up %s\n", o.out)
	case !changed && !o.reimport:
		fmt.Fprintf(w, "✓ tunnel unchanged (if it is not in the WireGuard app, run again with --reimport)\n")
		if _, err := tunnelAPI(o.cluster); err != nil {
			if err := startTunnel(w, strings.TrimSuffix(filepath.Base(o.out), ".conf"), 5*time.Second); err != nil {
				return nil, err
			}
		}
	default:
		if err := openInWireGuard(w, o.out); err != nil {
			return nil, err
		}
	}
	return &joinResult{domain: domain}, nil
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
func ensureResolver(w io.Writer, domain, server string) error {
	if runtime.GOOS != "darwin" {
		fmt.Fprintf(w, "→ point %s at DNS server %s (for example with systemd-resolved)\n", domain, server)
		return nil
	}
	path := "/etc/resolver/" + domain
	want := "nameserver " + server + "\n"
	if b, err := os.ReadFile(path); err == nil && string(b) == want {
		fmt.Fprintf(w, "✓ %s already sends %s to the tunnel\n", path, domain)
		return nil
	}
	fmt.Fprintf(w, "→ writing %s so only %s goes to the tunnel's DNS (sudo asks for your password once)\n", path, domain)
	c := exec.Command("sudo", "sh", "-c", fmt.Sprintf("mkdir -p /etc/resolver && printf 'nameserver %%s\\n' %q > %q", server, path))
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := c.Run(); err != nil {
		return fmt.Errorf("writing %s: %w (or run with --no-dns and add it yourself)", path, err)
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
			return fmt.Errorf("the tunnel is not working yet; activate it in the WireGuard app, then run `k8scmdr vpn check`")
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
		Args:  cobra.ExactArgs(1),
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
			name := defaultPeerName()
			peers, _, err := s.Peers(ctx)
			me := fmt.Errorf("no peer %s", name)
			if err != nil {
				me = err
			}
			for _, p := range peers {
				if p.Name == name {
					me = nil
				}
			}
			step("this machine is a peer ("+name+")", me, "run `k8scmdr vpn join "+args[0]+"`")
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
		Args:  cobra.ExactArgs(1),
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
			fmt.Fprintln(w, "NAME\tADDRESS\tOWNER\tADDED")
			for _, p := range peers {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", p.Name, p.Address, orDash(p.Owner), p.Added.Format(time.DateOnly))
			}
			return w.Flush()
		},
	}
}

func newVPNRemove() *cobra.Command {
	return &cobra.Command{
		Use:   "remove CLUSTER PEER",
		Short: "Remove a peer; its config stops working at once",
		Args:  cobra.ExactArgs(2),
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
		out string
		dns bool
	)
	cmd := &cobra.Command{
		Use:   "invite CLUSTER PEER",
		Short: "Make a VPN peer for someone else, or for CI, and write its config",
		Long: `Adds peer PEER to the cluster's WireGuard server with a new key and writes
its config, for a colleague whose machine cannot reach the API yet (the
public endpoint closes once someone joins) or for a CI job. Hand the file
over as a secret: it holds the peer's private key. ` + "`vpn remove`" + ` revokes it.

A colleague imports it in the WireGuard app, then runs
  k8scmdr cluster kubeconfig CLUSTER
A CI job on Linux, with --dns so sandbox names resolve through the tunnel:
  sudo wg-quick up ./PEER.conf`,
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
			peer, serverPub, err := s.AddPeer(ctx, name, inviter, pub)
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
			return nil
		},
	}
	cmd.Flags().StringVarP(&out, "output", "o", "", "where to write the config (default PEER.conf)")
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

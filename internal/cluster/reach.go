package cluster

import (
	"bufio"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	"k8s.io/client-go/tools/clientcmd"
)

// Kubeconfigs finds the kubeconfig to reach a cluster with. The public API
// endpoint only admits the address that last ran `cluster up`; over the
// cluster's VPN the API is reachable at the kubernetes Service's address
// (the first address of the service network, which the tunnel routes and
// the API certificate names) from anywhere. So when this machine has joined
// the VPN and the tunnel is up, that route is used.
type Kubeconfigs struct {
	// Dir holds <cluster>.yaml, written by `cluster up`.
	Dir string
	// WireGuardDir holds k8scmdr-<cluster>.conf, written by `vpn join`.
	WireGuardDir string
	// Dial checks an address answers; nil dials TCP for 1.5s.
	Dial func(addr string) bool
}

// Path returns the kubeconfig for name: the tunnel's when it answers, else
// the public one.
func (k Kubeconfigs) Path(name string) (string, error) {
	public := filepath.Join(k.Dir, name+".yaml")
	if _, err := os.Stat(public); err != nil {
		return "", fmt.Errorf("no kubeconfig for %s on this machine; run `k8scmdr cluster kubeconfig %s`", name, name)
	}
	closed := k.PublicClosed(name)
	addr, up := k.TunnelAPI(name)
	if !up {
		if closed {
			return "", fmt.Errorf("%s's public API endpoint is closed and its API does not answer through this machine's VPN tunnel; activate the tunnel in the WireGuard app (`k8scmdr vpn check %s` says what is wrong), or run `k8scmdr cluster up` for it to open the endpoint again. A machine new to the cluster needs a config from an admin's `k8scmdr vpn invite %s NAME`, installed with `k8scmdr vpn join %s --config NAME.conf`", name, name, name, name)
		}
		return public, nil
	}
	vpnPath := filepath.Join(k.Dir, name+".vpn.yaml")
	if err := writeServer(public, vpnPath, "https://"+addr); err != nil {
		return public, nil
	}
	return vpnPath, nil
}

// apiAddressFromWireGuard reads the service network from a client config's
// AllowedIPs (the one route wider than a single address) and returns its
// first address, the kubernetes Service.
func apiAddressFromWireGuard(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), "=")
		if !ok || strings.TrimSpace(k) != "AllowedIPs" {
			continue
		}
		for _, r := range strings.Split(v, ",") {
			p, err := netip.ParsePrefix(strings.TrimSpace(r))
			if err != nil || p.IsSingleIP() || !p.Addr().Is4() {
				continue
			}
			return p.Masked().Addr().Next().String(), nil
		}
	}
	return "", sc.Err()
}

// writeServer copies a kubeconfig with every cluster's server replaced,
// rewriting it only when it changes.
func writeServer(from, to, server string) error {
	cfg, err := clientcmd.LoadFromFile(from)
	if err != nil {
		return err
	}
	for _, c := range cfg.Clusters {
		c.Server = server
	}
	b, err := clientcmd.Write(*cfg)
	if err != nil {
		return err
	}
	if cur, err := os.ReadFile(to); err == nil && string(cur) == string(b) {
		return nil
	}
	return os.WriteFile(to, b, 0o600)
}

func dialTCP(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, 1500*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// TunnelUp says whether name's API answers through this machine's VPN
// tunnel.
func (k Kubeconfigs) TunnelUp(name string) bool {
	addr, ok := k.TunnelAPI(name)
	return ok && addr != ""
}

// TunnelAPI is the API's address through name's tunnel, and whether it
// answers there.
func (k Kubeconfigs) TunnelAPI(name string) (string, bool) {
	if k.WireGuardDir == "" {
		return "", false
	}
	ip, err := apiAddressFromWireGuard(filepath.Join(k.WireGuardDir, "k8scmdr-"+name+".conf"))
	if err != nil || ip == "" {
		return "", false
	}
	dial := k.Dial
	if dial == nil {
		dial = dialTCP
	}
	addr := net.JoinHostPort(ip, "443")
	return addr, dial(addr)
}

// publicClosedPath marks that name's public API endpoint is closed.
func (k Kubeconfigs) publicClosedPath(name string) string {
	return filepath.Join(k.Dir, name+".public-api-closed")
}

// PublicClosed says whether name's public API endpoint was closed from
// this machine.
func (k Kubeconfigs) PublicClosed(name string) bool {
	_, err := os.Stat(k.publicClosedPath(name))
	return err == nil
}

// SetPublicClosed records whether name's public API endpoint is closed.
func (k Kubeconfigs) SetPublicClosed(name string, closed bool) error {
	p := k.publicClosedPath(name)
	if !closed {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	return os.WriteFile(p, []byte("closed by k8scmdr; `k8scmdr cluster up` opens it again\n"), 0o644)
}

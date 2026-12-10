package platform

import (
	"context"
	"fmt"
	"net"
	"slices"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/kube"
)

// dnsProbe is a name under the cluster's domain no sandbox can have (names
// are DNS labels without dots); any name there should be the gateway.
const dnsProbe = "k8scmdr-dns-check"

// waitGatewayDNS waits until the DNS servers that answer sandbox names, the
// cluster's CoreDNS for pods and the VPN's for laptops, answer with impl's
// gateway Service. A ConfigMap change reaches a pod only after the kubelet's
// next sync, a minute or two, and a laptop that asks before then caches the
// public "no such name" for the zone's negative TTL.
func waitGatewayDNS(ctx context.Context, cfg *rest.Config, k kubernetes.Interface, domain string, impl v1alpha1.GatewayImplementation, vpn bool, timeout time.Duration) error {
	ns, name := GatewayService(impl)
	svc, err := k.CoreV1().Services(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("gateway Service %s/%s: %w", ns, name, err)
	}
	want := svc.Spec.ClusterIP
	servers := [][2]string{{"kube-system", "kube-dns"}}
	if vpn {
		servers = append(servers, [2]string{Namespace, "k8scmdr-vpn-dns"})
	}
	host := dnsProbe + "." + domain
	for _, s := range servers {
		fwd := kube.NewForwarder(cfg, k, s[0], s[1], 53, nil)
		r := &net.Resolver{
			PreferGo: true,
			// A stream connection makes Go's resolver speak DNS over TCP,
			// which is what a port-forward carries.
			Dial: func(ctx context.Context, _, _ string) (net.Conn, error) { return fwd.Dial(ctx) },
		}
		var got []string
		err := wait.PollUntilContextTimeout(ctx, 5*time.Second, timeout, true, func(ctx context.Context) (bool, error) {
			qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			got, _ = r.LookupHost(qctx, host)
			if !slices.Contains(got, want) {
				fwd.Reset()
				return false, nil
			}
			return true, nil
		})
		fwd.Reset()
		if err != nil {
			return fmt.Errorf("%s/%s still answers %s with %v, not the gateway %s, after %s", s[0], s[1], host, got, want, timeout)
		}
	}
	return nil
}

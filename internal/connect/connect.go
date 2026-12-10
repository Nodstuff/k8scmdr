// Package connect reaches a cluster's sandboxes and registry from a laptop
// without exposing anything outside the cluster. It serves
// http://<name>.<cluster>.localhost:<port> locally (browsers and curl send
// *.localhost to loopback) and forwards each request to the sandboxes
// Gateway with the Host rewritten to <name>.<cluster>.<zone>, so routes only
// ever know their real hostnames. The registry is forwarded as plain TCP,
// and Docker and crane accept plain HTTP for localhost.
package connect

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"strings"
	"sync"
	"syscall"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/kube"
	"github.com/Nodstuff/k8scmdr/internal/platform"
)

// Options configure a connection.
type Options struct {
	Kubeconfig string
	// HTTPAddr serves the sandboxes, such as "127.0.0.1:8080".
	HTTPAddr string
	// RegistryAddr serves Zot, such as "127.0.0.1:5055". Not 5000: macOS's
	// AirPlay receiver holds it.
	RegistryAddr string
	// AnyPortIfBusy listens on a free port instead when HTTPAddr's or
	// RegistryAddr's port is taken: for defaults, not ports someone chose.
	AnyPortIfBusy bool
	Log           io.Writer
}

// Gateway is what the connection serves.
type Gateway struct {
	// Domain is <cluster>.<zone>, from the sandboxes Gateway's listener.
	Domain string
	// Cluster is Domain's first label.
	Cluster string
}

// LocalHost maps a real sandbox hostname to the one connect serves.
func (g Gateway) LocalHost(name string) string { return name + "." + g.Cluster + ".localhost" }

// realHost maps a Host header to the Gateway's hostname. It accepts
// <x>.<cluster>.localhost, and real hostnames unchanged.
func (g Gateway) realHost(host string) (string, bool) {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if prefix, ok := strings.CutSuffix(host, "."+g.Cluster+".localhost"); ok && prefix != "" {
		return prefix + "." + g.Domain, true
	}
	if strings.HasSuffix(host, "."+g.Domain) {
		return host, true
	}
	return "", false
}

var gatewayGVR = schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways"}

// FindGateway reads the sandboxes Gateway's wildcard hostname.
func FindGateway(ctx context.Context, d dynamic.Interface) (Gateway, error) {
	gw, err := d.Resource(gatewayGVR).Namespace(platform.Namespace).Get(ctx, "sandboxes", metav1.GetOptions{})
	if err != nil {
		return Gateway{}, fmt.Errorf("sandboxes gateway: %w (has the platform been installed? try `cluster bootstrap`)", err)
	}
	listeners, _, _ := unstructured.NestedSlice(gw.Object, "spec", "listeners")
	for _, l := range listeners {
		m, _ := l.(map[string]any)
		h, _ := m["hostname"].(string)
		if domain, ok := strings.CutPrefix(h, "*."); ok {
			cluster, _, _ := strings.Cut(domain, ".")
			return Gateway{Domain: domain, Cluster: cluster}, nil
		}
	}
	return Gateway{}, errors.New("sandboxes gateway has no *.<cluster>.<zone> listener")
}

// Session is a running connection.
type Session struct {
	Gateway  Gateway
	HTTP     net.Addr
	Registry net.Addr

	wg     sync.WaitGroup
	cancel context.CancelFunc
	srv    *http.Server
	fwds   []*kube.Forwarder
	errs   chan error
}

// Start opens both local listeners and returns once they accept. Pods are
// found, and port-forwards opened, lazily on the first connection and again
// whenever a forward breaks.
func Start(ctx context.Context, o Options) (*Session, error) {
	cfg, err := clientcmd.BuildConfigFromFlags("", o.Kubeconfig)
	if err != nil {
		return nil, err
	}
	k, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	d, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	gw, err := FindGateway(ctx, d)
	if err != nil {
		return nil, err
	}
	gwSvc, err := gatewayService(ctx, k)
	if err != nil {
		return nil, err
	}
	log := o.Log
	if log == nil {
		log = io.Discard
	}
	gwFwd := kube.NewForwarder(cfg, k, gwSvc.ns, gwSvc.name, 80, log)
	zot := kube.NewForwarder(cfg, k, platform.Namespace, "zot", 5000, log)

	httpLn, err := listen(o.HTTPAddr, o.AnyPortIfBusy)
	if err != nil {
		return nil, err
	}
	regLn, err := listen(o.RegistryAddr, o.AnyPortIfBusy)
	if err != nil {
		httpLn.Close()
		return nil, err
	}

	ctx, cancel := context.WithCancel(ctx)
	s := &Session{
		Gateway:  gw,
		HTTP:     httpLn.Addr(),
		Registry: regLn.Addr(),
		cancel:   cancel,
		fwds:     []*kube.Forwarder{gwFwd, zot},
		errs:     make(chan error, 2),
	}
	s.srv = &http.Server{Handler: proxy(gw, gwFwd, log), ReadHeaderTimeout: 30 * time.Second}
	s.wg.Add(2)
	go func() {
		defer s.wg.Done()
		if err := s.srv.Serve(httpLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.errs <- err
		}
	}()
	go func() {
		defer s.wg.Done()
		serveTCP(ctx, regLn, zot, log)
	}()
	go func() {
		<-ctx.Done()
		s.srv.Close()
		regLn.Close()
	}()
	return s, nil
}

// Wait blocks until ctx ends or a listener fails, then closes everything.
func (s *Session) Wait(ctx context.Context) error {
	var err error
	select {
	case <-ctx.Done():
	case err = <-s.errs:
	}
	s.Close()
	return err
}

// Close stops the listeners and every port-forward.
func (s *Session) Close() {
	s.cancel()
	s.wg.Wait()
	for _, f := range s.fwds {
		f.Reset()
	}
}

func proxy(gw Gateway, gwFwd *kube.Forwarder, log io.Writer) http.Handler {
	rp := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetXForwarded()
			r.Out.URL.Scheme = "http"
			r.Out.URL.Host = "gateway"
			host, _ := gw.realHost(r.In.Host)
			r.Out.Host = host
		},
		Transport: &retryOnce{
			fwd: gwFwd,
			next: &http.Transport{
				DialContext:         func(ctx context.Context, _, _ string) (net.Conn, error) { return gwFwd.Dial(ctx) },
				MaxIdleConnsPerHost: 16,
				IdleConnTimeout:     90 * time.Second,
			},
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			fmt.Fprintf(log, "connect: %s %s: %v\n", r.Host, r.URL.Path, err)
			http.Error(w, "k8scmdr connect: "+err.Error(), http.StatusBadGateway)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := gw.realHost(r.Host); !ok {
			http.Error(w, fmt.Sprintf("k8scmdr connect serves http://<name>.%s.localhost; %q is not one of those", gw.Cluster, r.Host), http.StatusNotFound)
			return
		}
		rp.ServeHTTP(w, r)
	})
}

// retryOnce resends a bodiless request once after a transport error. A
// forward to a pod that just died still accepts locally, so the first
// request after a gateway restart would otherwise fail.
type retryOnce struct {
	fwd  *kube.Forwarder
	next *http.Transport
}

func (t *retryOnce) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(r)
	if err == nil || r.Context().Err() != nil || (r.Body != nil && r.Body != http.NoBody) {
		return resp, err
	}
	t.fwd.Reset()
	t.next.CloseIdleConnections()
	return t.next.RoundTrip(r)
}

func serveTCP(ctx context.Context, ln net.Listener, f *kube.Forwarder, log io.Writer) {
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer c.Close()
			up, err := f.Dial(ctx)
			if err != nil {
				fmt.Fprintf(log, "connect: registry: %v\n", err)
				return
			}
			defer up.Close()
			stop := context.AfterFunc(ctx, func() { c.Close(); up.Close() })
			defer stop()
			pipe(c, up)
		}()
	}
}

// pipe copies both ways until either side closes.
func pipe(a, b net.Conn) {
	done := make(chan struct{}, 2)
	cp := func(dst, src net.Conn) {
		// Either side closing ends the copy; there is no one to report to.
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
		done <- struct{}{}
	}
	go cp(a, b)
	go cp(b, a)
	<-done
	<-done
}

type svcRef struct{ ns, name string }

// gatewayService finds the cluster's k8scmdr-gateway Service, wherever its
// gateway implementation puts it.
func gatewayService(ctx context.Context, k kubernetes.Interface) (svcRef, error) {
	for _, impl := range []v1alpha1.GatewayImplementation{v1alpha1.GatewayPortus, v1alpha1.GatewayEnvoy} {
		ns, name := platform.GatewayService(impl)
		_, err := k.CoreV1().Services(ns).Get(ctx, name, metav1.GetOptions{})
		if err == nil {
			return svcRef{ns, name}, nil
		}
		if !apierrors.IsNotFound(err) {
			return svcRef{}, err
		}
	}
	return svcRef{}, fmt.Errorf("no k8scmdr-gateway Service: run `k8scmdr cluster up`")
}

// listen listens on addr, or on a free port of the same host when addr's
// port is taken and anyPort is set.
func listen(addr string, anyPort bool) (net.Listener, error) {
	ln, err := net.Listen("tcp", addr)
	if err == nil || !anyPort || !errors.Is(err, syscall.EADDRINUSE) {
		return ln, err
	}
	host, _, splitErr := net.SplitHostPort(addr)
	if splitErr != nil {
		return nil, err
	}
	return net.Listen("tcp", net.JoinHostPort(host, "0"))
}

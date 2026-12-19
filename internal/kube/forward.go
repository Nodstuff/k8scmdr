// Package kube holds the Kubernetes plumbing k8scmdr shares: port-forwards
// to Services, which is how the laptop reaches anything in a cluster.
package kube

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/httpstream" //nolint:staticcheck // client-go 0.37 portforward still takes this type
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"
)

// Forwarder keeps one port-forward to a ready pod behind a Service port,
// opening it on first use and again after it breaks (pod restarted, node
// drained, laptop slept).
type Forwarder struct {
	cfg  *rest.Config
	k    kubernetes.Interface
	ns   string
	svc  string
	port int32
	log  io.Writer

	mu    sync.Mutex
	local string // 127.0.0.1:<port> while a forward runs
	stop  chan struct{}
	done  chan struct{}
}

// NewForwarder forwards to port of Service ns/svc. log receives one line
// per forward opened and client-go's errors; nil discards them.
func NewForwarder(cfg *rest.Config, k kubernetes.Interface, ns, svc string, port int32, log io.Writer) *Forwarder {
	if log == nil {
		log = io.Discard
	}
	return &Forwarder{cfg: cfg, k: k, ns: ns, svc: svc, port: port, log: log}
}

// Dial connects to the Service port through the forward.
func (f *Forwarder) Dial(ctx context.Context) (net.Conn, error) {
	for attempt := 0; ; attempt++ {
		addr, err := f.ensure(ctx)
		if err != nil {
			return nil, err
		}
		var d net.Dialer
		c, err := d.DialContext(ctx, "tcp", addr)
		if err == nil || attempt == 1 {
			return c, err
		}
		f.Reset()
	}
}

func (f *Forwarder) ensure(ctx context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.local != "" {
		select {
		case <-f.done:
			f.closeLocked()
		default:
			return f.local, nil
		}
	}
	pod, port, err := resolve(ctx, f.k, f.ns, f.svc, f.port)
	if err != nil {
		return "", err
	}
	dialer, err := podDialer(f.cfg, f.k, f.ns, pod)
	if err != nil {
		return "", err
	}
	stop, ready, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	pf, err := portforward.NewOnAddresses(dialer, []string{"127.0.0.1"}, []string{"0:" + strconv.Itoa(int(port))}, stop, ready, io.Discard, f.log)
	if err != nil {
		return "", err
	}
	errc := make(chan error, 1)
	go func() {
		errc <- pf.ForwardPorts()
		close(done)
	}()
	select {
	case <-ready:
	case err := <-errc:
		return "", fmt.Errorf("port-forward to %s/%s: %w", f.ns, pod, err)
	case <-ctx.Done():
		close(stop)
		return "", ctx.Err()
	}
	ports, err := pf.GetPorts()
	if err != nil || len(ports) == 0 {
		close(stop)
		return "", fmt.Errorf("port-forward to %s/%s: no local port", f.ns, pod)
	}
	f.local, f.stop, f.done = net.JoinHostPort("127.0.0.1", strconv.Itoa(int(ports[0].Local))), stop, done
	fmt.Fprintf(f.log, "connect: forwarding %s/%s via pod %s\n", f.ns, f.svc, pod)
	return f.local, nil
}

// Reset closes the forward; the next Dial opens a new one.
func (f *Forwarder) Reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closeLocked()
}

func (f *Forwarder) closeLocked() {
	if f.stop != nil {
		select {
		case <-f.stop:
		default:
			close(f.stop)
		}
	}
	f.local, f.stop, f.done = "", nil, nil
}

// podDialer prefers the WebSocket tunnel and falls back to SPDY, as kubectl does.
func podDialer(cfg *rest.Config, k kubernetes.Interface, ns, pod string) (httpstream.Dialer, error) {
	u := k.CoreV1().RESTClient().Post().Resource("pods").Namespace(ns).Name(pod).SubResource("portforward").URL()
	rt, upgrader, err := spdy.RoundTripperFor(cfg)
	if err != nil {
		return nil, err
	}
	spdyDialer := spdy.NewDialer(upgrader, &http.Client{Transport: rt}, http.MethodPost, u)
	ws, err := portforward.NewSPDYOverWebsocketDialer(u, cfg)
	if err != nil {
		return nil, err
	}
	return portforward.NewFallbackDialer(ws, spdyDialer, func(err error) bool {
		return httpstream.IsUpgradeFailure(err) || httpstream.IsHTTPSProxyError(err)
	}), nil
}

// resolve picks a ready pod behind the Service and the container port its
// port maps to.
func resolve(ctx context.Context, k kubernetes.Interface, ns, name string, port int32) (string, int32, error) {
	svc, err := k.CoreV1().Services(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return "", 0, err
	}
	var target *intstr.IntOrString
	for _, p := range svc.Spec.Ports {
		if p.Port == port {
			t := p.TargetPort
			target = &t
		}
	}
	if target == nil {
		return "", 0, fmt.Errorf("service %s/%s has no port %d", ns, name, port)
	}
	if len(svc.Spec.Selector) == 0 {
		return "", 0, fmt.Errorf("service %s/%s has no selector", ns, name)
	}
	pods, err := k.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: labels.SelectorFromSet(svc.Spec.Selector).String()})
	if err != nil {
		return "", 0, err
	}
	for i := range pods.Items {
		pod := &pods.Items[i]
		if pod.DeletionTimestamp != nil || !ready(pod) {
			continue
		}
		if p, ok := containerPort(pod, *target, port); ok {
			return pod.Name, p, nil
		}
	}
	return "", 0, errors.New("no ready pod behind service " + ns + "/" + name)
}

func ready(pod *corev1.Pod) bool {
	if pod.Status.Phase != corev1.PodRunning {
		return false
	}
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

func containerPort(pod *corev1.Pod, target intstr.IntOrString, svcPort int32) (int32, bool) {
	switch {
	case target.Type == intstr.Int && target.IntVal != 0:
		return target.IntVal, true
	case target.Type == intstr.String && target.StrVal != "":
		for _, c := range pod.Spec.Containers {
			for _, p := range c.Ports {
				if p.Name == target.StrVal {
					return p.ContainerPort, true
				}
			}
		}
		return 0, false
	default: // unset targetPort means the service port
		return svcPort, true
	}
}

// RESTConfig loads a kubeconfig file.
func RESTConfig(kubeconfig string) (*rest.Config, error) {
	cfg, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	if err != nil {
		return nil, err
	}
	// client-go's default of 5 requests a second (burst 10) queues the
	// TUI's refresh and a deploy's waits behind each other; kubectl allows
	// as much as this.
	cfg.QPS, cfg.Burst = 50, 100
	return cfg, nil
}

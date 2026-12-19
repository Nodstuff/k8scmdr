// Package core runs a cluster's shared core services and the tenants
// sandboxes take on them. Each service is a Provider: it installs itself
// with Helm and can create and delete a tenant (a database, an account, an
// OIDC client), returning the tenant's connection details. Which providers
// a cluster runs comes from spec.core; nothing here knows about any app.
package core

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"regexp"
	"slices"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/kube"
	"github.com/Nodstuff/k8scmdr/internal/platform"
)

// Namespace holds the core services and the tenant records.
const Namespace = "k8scmdr-core"

// Provider is one kind of shared core service.
type Provider interface {
	// Components are the Helm releases that run the service.
	Components(e *Env, spec v1alpha1.ClusterCore) []platform.Component
	// Prepare runs before the components install, for state Helm must not
	// own (NATS's account list, which tenants change).
	Prepare(ctx context.Context, e *Env) error
	// Ready runs after the components are ready (Dex's admin user).
	Ready(ctx context.Context, e *Env) error
	// CreateTenant creates or updates the tenant and returns its connection
	// details. prev holds what an earlier create returned, so passwords
	// stay the same when it runs again.
	CreateTenant(ctx context.Context, e *Env, t Tenant, prev map[string]string) (map[string]string, error)
	// DeleteTenant removes the tenant and its data. Deleting a tenant that
	// does not exist succeeds.
	DeleteTenant(ctx context.Context, e *Env, t Tenant) error
	// Keys are the connection details CreateTenant returns, so a Project's
	// wiring can be checked and rendered before any tenant exists.
	Keys() []string
	// TenantOptions applies a Project's options for this provider (its
	// core.<svc>.options) to the tenant, rejecting keys it does not know.
	TenantOptions(t *Tenant, opts map[string]any) error
}

// decodeOptions decodes a Project's provider options into v, strictly.
func decodeOptions(provider string, opts map[string]any, v any) error {
	if len(opts) == 0 {
		return nil
	}
	b, err := json.Marshal(opts)
	if err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return fmt.Errorf("%s options: %w", provider, err)
	}
	return nil
}

// providers in install order: Dex and apps may depend on Postgres.
var providers = []struct {
	name string
	p    Provider
}{
	{"postgres", postgres{}},
	{"nats", natsProvider{}},
	{"dex", dex{}},
}

// Lookup returns the named provider.
func Lookup(name string) (Provider, bool) {
	for _, e := range providers {
		if e.name == name {
			return e.p, true
		}
	}
	return nil, false
}

// Tenant is one sandbox's share of the core.
type Tenant struct {
	Name string
	// Extensions are Postgres extensions to create, as admin, in the
	// tenant's database before the tenant can connect.
	Extensions []string
	// RedirectURIs for the tenant's OIDC client.
	RedirectURIs []string
	// Public makes the OIDC client public: no secret, for browser apps
	// that log in with PKCE.
	Public bool
	// JetStreamMaxMem and JetStreamMaxFile cap the tenant's NATS account,
	// such as "512M"; empty means the provider's defaults.
	JetStreamMaxMem, JetStreamMaxFile string
	// Providers limits CreateTenant to these providers; nil means every
	// provider the cluster runs.
	Providers []string
}

var tenantName = regexp.MustCompile(`^[a-z]([-a-z0-9]*[a-z0-9])?$`)

// ValidateName checks a tenant name: a DNS label of at most 20 characters,
// like a sandbox's.
func ValidateName(name string) error {
	if len(name) > 20 || !tenantName.MatchString(name) {
		return fmt.Errorf("tenant name %q: want lowercase letters, digits and '-', starting with a letter, at most 20 characters", name)
	}
	return nil
}

// ident maps a tenant name to an identifier safe in SQL and NATS config.
func ident(prefix, name string) string {
	return prefix + strings.ReplaceAll(name, "-", "_")
}

// Env is one cluster, reached from this machine.
type Env struct {
	Cluster *v1alpha1.Cluster
	Kube    kubernetes.Interface
	Config  *rest.Config
	Helm    *platform.Installer
	Log     io.Writer
	// InCluster dials Services directly, for k8scmdr running in a pod;
	// otherwise each Service is reached through a port-forward.
	InCluster bool

	fwds map[string]*kube.Forwarder
}

// NewEnv connects to the cluster behind kubeconfig.
func NewEnv(c *v1alpha1.Cluster, kubeconfig string, helm *platform.Installer, log io.Writer) (*Env, error) {
	cfg, err := kube.RESTConfig(kubeconfig)
	if err != nil {
		return nil, err
	}
	k, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	if log == nil {
		log = io.Discard
	}
	return &Env{Cluster: c, Kube: k, Config: cfg, Helm: helm, Log: log}, nil
}

// Domain is <cluster>.<zone>, where sandboxes and Dex are served.
func (e *Env) Domain() string { return e.Cluster.Name + "." + e.Cluster.Spec.DNS.Zone }

// Dialer connects to one Service port.
type Dialer interface {
	Dial(ctx context.Context) (net.Conn, error)
}

// Forward returns a way to reach a Service port in the core namespace: a
// port-forward from a laptop, the Service itself from inside the cluster.
func (e *Env) Forward(svc string, port int32) Dialer {
	return e.DialService(Namespace, svc, port)
}

// DialService reaches a port of Service ns/svc, as Forward does.
func (e *Env) DialService(ns, svc string, port int32) Dialer {
	if e.InCluster {
		return direct(fmt.Sprintf("%s.%s.svc:%d", svc, ns, port))
	}
	key := fmt.Sprintf("%s/%s:%d", ns, svc, port)
	if f, ok := e.fwds[key]; ok {
		return f
	}
	if e.fwds == nil {
		e.fwds = map[string]*kube.Forwarder{}
	}
	f := kube.NewForwarder(e.Config, e.Kube, ns, svc, port, nil)
	e.fwds[key] = f
	return f
}

type direct string

func (d direct) Dial(ctx context.Context) (net.Conn, error) {
	var nd net.Dialer
	return nd.DialContext(ctx, "tcp", string(d))
}

// Close stops every port-forward.
func (e *Env) Close() {
	for _, f := range e.fwds {
		f.Reset()
	}
}

// secret reads one key of a Secret in the core namespace.
func (e *Env) secret(ctx context.Context, name, key string) (string, error) {
	s, err := e.Kube.CoreV1().Secrets(Namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	v, ok := s.Data[key]
	if !ok {
		return "", fmt.Errorf("secret %s/%s has no %q", Namespace, name, key)
	}
	return string(v), nil
}

// ensureNamespace creates the core namespace if it is missing.
func (e *Env) ensureNamespace(ctx context.Context) error {
	_, err := e.Kube.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: Namespace}}, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return nil
	}
	return err
}

// enabled returns the cluster's providers in install order.
func enabled(c *v1alpha1.Cluster) ([]string, error) {
	byProvider := map[string]string{}
	for key, cc := range c.Spec.Core {
		name := cc.Provider
		if name == "" {
			name = key
		}
		if _, ok := Lookup(name); !ok {
			return nil, fmt.Errorf("spec.core.%s: no core provider %q (have %s)", key, name, strings.Join(Names(), ", "))
		}
		if other, dup := byProvider[name]; dup {
			return nil, fmt.Errorf("spec.core.%s and spec.core.%s both use provider %q", other, key, name)
		}
		byProvider[name] = key
	}
	var out []string
	for _, p := range providers {
		if _, ok := byProvider[p.name]; ok {
			out = append(out, p.name)
		}
	}
	return out, nil
}

// Names lists every provider.
func Names() []string {
	var n []string
	for _, p := range providers {
		n = append(n, p.name)
	}
	return n
}

func specFor(c *v1alpha1.Cluster, provider string) v1alpha1.ClusterCore {
	for key, cc := range c.Spec.Core {
		if cc.Provider == provider || (cc.Provider == "" && key == provider) {
			return cc
		}
	}
	return v1alpha1.ClusterCore{}
}

// Install installs or upgrades every provider the cluster lists, and
// uninstalls those it no longer lists.
func Install(ctx context.Context, e *Env) error {
	names, err := enabled(e.Cluster)
	if err != nil {
		return err
	}
	if err := removeUnlisted(ctx, e, names); err != nil {
		return err
	}
	if len(names) == 0 {
		return nil
	}
	if err := e.ensureNamespace(ctx); err != nil {
		return err
	}
	if err := platform.ApplyNetworkPolicy(ctx, e.Kube, Namespace, networkPolicy(e.Cluster)); err != nil {
		return fmt.Errorf("core network policy: %w", err)
	}
	for _, name := range names {
		p, _ := Lookup(name)
		if err := p.Prepare(ctx, e); err != nil {
			return fmt.Errorf("core %s: %w", name, err)
		}
		if err := e.Helm.Apply(ctx, p.Components(e, specFor(e.Cluster, name))...); err != nil {
			return fmt.Errorf("core %s: %w", name, err)
		}
		if err := p.Ready(ctx, e); err != nil {
			return fmt.Errorf("core %s: %w", name, err)
		}
	}
	return nil
}

// removeUnlisted uninstalls the releases of providers not in keep, if
// k8scmdr installed them, refusing while a tenant still uses one.
func removeUnlisted(ctx context.Context, e *Env, keep []string) error {
	for _, pv := range providers {
		if slices.Contains(keep, pv.name) {
			continue
		}
		for _, comp := range pv.p.Components(e, v1alpha1.ClusterCore{}) {
			exists, ours, err := e.Helm.Managed(comp.Release, comp.Namespace)
			if err != nil {
				return fmt.Errorf("core %s: %w", pv.name, err)
			}
			if !exists || !ours {
				continue
			}
			if err := RefuseIfTenants(ctx, e.Kube, []string{pv.name}); err != nil {
				return err
			}
			fmt.Fprintf(e.Log, "core: removing %s (spec.core no longer lists %s)…\n", comp.Release, pv.name)
			if err := e.Helm.Uninstall(ctx, comp.Release, comp.Namespace); err != nil {
				return fmt.Errorf("core %s: %w", pv.name, err)
			}
		}
	}
	return nil
}

// Removed lists the providers prev runs and next does not.
func Removed(prev, next *v1alpha1.Cluster) ([]string, error) {
	was, err := enabled(prev)
	if err != nil {
		return nil, err
	}
	now, err := enabled(next)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(was, func(p string) bool { return slices.Contains(now, p) }), nil
}

// RefuseIfTenants returns an error naming the tenants that still have
// details on any of the providers.
func RefuseIfTenants(ctx context.Context, k kubernetes.Interface, providers []string) error {
	l, err := k.CoreV1().Secrets(Namespace).List(ctx, metav1.ListOptions{LabelSelector: TenantLabel})
	if err != nil {
		return fmt.Errorf("listing tenants: %w", err)
	}
	var msgs []string
	for _, p := range providers {
		var users []string
		for _, s := range l.Items {
			for key := range s.Data {
				if strings.HasPrefix(key, p+".") {
					users = append(users, s.Labels[TenantLabel])
					break
				}
			}
		}
		if len(users) > 0 {
			sort.Strings(users)
			msgs = append(msgs, fmt.Sprintf("%s by %s", p, strings.Join(users, ", ")))
		}
	}
	if len(msgs) == 0 {
		return nil
	}
	return fmt.Errorf("spec.core drops core services tenants still use (%s); delete those tenants with `k8scmdr tenant delete`, or the sandboxes that own them, first", strings.Join(msgs, "; "))
}

// TenantLabel marks a tenant's record Secret.
const TenantLabel = "k8scmdr.dev/tenant"

func recordName(tenant string) string { return "tenant-" + tenant }

// Record is a tenant's connection details, keyed "<provider>.<key>".
type Record map[string]string

// For returns one provider's details, keys unprefixed.
func (r Record) For(provider string) map[string]string {
	out := map[string]string{}
	for k, v := range r {
		if rest, ok := strings.CutPrefix(k, provider+"."); ok {
			out[rest] = v
		}
	}
	return out
}

// CreateTenant creates the tenant on every core provider and stores its
// details in the Secret tenant-<name> in the core namespace, which is also
// how tenants are listed. Running it again converges and keeps passwords.
func CreateTenant(ctx context.Context, e *Env, t Tenant) (Record, error) {
	if err := ValidateName(t.Name); err != nil {
		return nil, err
	}
	names, err := enabled(e.Cluster)
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("cluster %s runs no core services; add spec.core and run `cluster up`", e.Cluster.Name)
	}
	prev, err := GetTenant(ctx, e, t.Name)
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, err
	}
	if t.Providers != nil {
		for _, want := range t.Providers {
			if !slices.Contains(names, want) {
				return nil, fmt.Errorf("cluster %s does not run %s (it runs %s); add it to spec.core", e.Cluster.Name, want, strings.Join(names, ", "))
			}
		}
		names = slices.DeleteFunc(names, func(n string) bool { return !slices.Contains(t.Providers, n) })
	}
	rec := Record{}
	maps.Copy(rec, prev)
	for _, name := range names {
		p, _ := Lookup(name)
		got, err := p.CreateTenant(ctx, e, t, prev.For(name))
		if err != nil {
			return rec, fmt.Errorf("tenant %s on %s: %w", t.Name, name, err)
		}
		for k, v := range got {
			rec[name+"."+k] = v
		}
		// Save after each provider, so a failure part way keeps the
		// passwords already handed out.
		if err := saveRecord(ctx, e, t.Name, rec); err != nil {
			return rec, err
		}
	}
	return rec, nil
}

// DeleteTenant removes the tenant from every provider, newest first, then
// its record. A provider that fails stops the delete with the record kept,
// so running it again finishes the job.
func DeleteTenant(ctx context.Context, e *Env, name string) error {
	if err := ValidateName(name); err != nil {
		return err
	}
	names, err := enabled(e.Cluster)
	if err != nil {
		return err
	}
	slices.Reverse(names)
	t := Tenant{Name: name}
	for _, n := range names {
		p, _ := Lookup(n)
		if err := p.DeleteTenant(ctx, e, t); err != nil {
			return fmt.Errorf("tenant %s on %s: %w", name, n, err)
		}
	}
	err = e.Kube.CoreV1().Secrets(Namespace).Delete(ctx, recordName(name), metav1.DeleteOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// GetTenant reads a tenant's record.
func GetTenant(ctx context.Context, e *Env, name string) (Record, error) {
	s, err := e.Kube.CoreV1().Secrets(Namespace).Get(ctx, recordName(name), metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	rec := Record{}
	for k, v := range s.Data {
		rec[k] = string(v)
	}
	return rec, nil
}

// ListTenants returns every tenant's name.
func ListTenants(ctx context.Context, e *Env) ([]string, error) {
	l, err := e.Kube.CoreV1().Secrets(Namespace).List(ctx, metav1.ListOptions{LabelSelector: TenantLabel})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, s := range l.Items {
		out = append(out, s.Labels[TenantLabel])
	}
	sort.Strings(out)
	return out, nil
}

func saveRecord(ctx context.Context, e *Env, name string, rec Record) error {
	data := map[string][]byte{}
	for k, v := range rec {
		data[k] = []byte(v)
	}
	s := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      recordName(name),
			Namespace: Namespace,
			Labels:    map[string]string{TenantLabel: name, "app.kubernetes.io/managed-by": "k8scmdr"},
		},
		Data: data,
	}
	secrets := e.Kube.CoreV1().Secrets(Namespace)
	_, err := secrets.Update(ctx, s, metav1.UpdateOptions{})
	if apierrors.IsNotFound(err) {
		_, err = secrets.Create(ctx, s, metav1.CreateOptions{})
	}
	return err
}

// password returns a random password safe in URLs and config files.
func password() string { return rand.Text() }

// keep returns prev[key] if set, else a new password.
func keep(prev map[string]string, key string) string {
	if v := prev[key]; v != "" {
		return v
	}
	return password()
}

// Package sandbox runs a sandbox's whole lifecycle on a cluster: tenants
// on the core, images built here and pushed to the cluster's registry, the
// chart installed into its own namespace, and everything removed again.
package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
	authv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"sigs.k8s.io/yaml"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/build"
	"github.com/Nodstuff/k8scmdr/internal/core"
	"github.com/Nodstuff/k8scmdr/internal/platform"
	"github.com/Nodstuff/k8scmdr/internal/project"
)

const (
	// RecordName is the Secret in a sandbox's namespace that holds what
	// k8scmdr needs to deploy it again: its spec, generated values and
	// images.
	RecordName = "k8scmdr-sandbox"

	LabelSandbox = project.LabelSandbox
	LabelOwner   = project.LabelOwner
	LabelProject = "k8scmdr.dev/project"
	// AnnotationExpiresAt is when the reaper deletes the sandbox (RFC 3339).
	AnnotationExpiresAt = "k8scmdr.dev/expires-at"
	// DefaultTTL is how long a sandbox lives after its last deploy when its
	// spec sets no ttl.
	DefaultTTL   = 24 * time.Hour
	labelManaged = "app.kubernetes.io/managed-by"

	// InstallTimeout covers charts whose hooks run migrations and seeds.
	InstallTimeout = 20 * time.Minute
)

// Env is a cluster plus where charts come from.
type Env struct {
	Core    *core.Env
	Fetcher *project.Fetcher
	Log     io.Writer
	// Scope says which kinds the cluster namespaces; nil uses a built-in
	// list.
	Scope project.Scope
	// Uninstall removes a release; nil uses Core.Helm. For tests.
	Uninstall func(ctx context.Context, name, ns string) error
	// Dynamic and Mapper reach custom and cluster-scoped kinds; nil builds
	// them from Core.Config. For tests.
	Dynamic dynamic.Interface
	Mapper  meta.RESTMapper

	user *authv1.UserInfo // who the cluster says is calling, once asked
	me   string
}

func (e *Env) logf(format string, a ...any) {
	if e.Log != nil {
		fmt.Fprintf(e.Log, format, a...)
	}
}

// Record is what a deploy leaves behind for the next one.
type Record struct {
	Sandbox *v1alpha1.Sandbox
	// SandboxDir resolves the Sandbox's relative paths.
	SandboxDir string
	Randoms    map[string]string
	Images     map[string]build.Image
	Release    string
	DeployedAt time.Time
	// ClusterScoped are the cluster-scoped objects the release makes, which
	// the Project allows; `down` and `status` look for them.
	ClusterScoped []ClusterObject
}

// Options for Deploy.
type Options struct {
	Sandbox    *v1alpha1.Sandbox
	SandboxDir string
	Project    *project.Entry
	// NoBuild deploys the images the last deploy pushed.
	NoBuild bool
	// Only builds just these images and reuses the rest.
	Only []string
	// Builder forces docker or container for Dockerfiles.
	Builder string
}

// Result is a deployed sandbox.
type Result struct {
	Namespace string
	Release   string
	URLs      []string
	Images    map[string]build.Image
	// Login is the Dex admin's email and password, when the sandbox has a
	// Dex tenant.
	Login []string
	// ExpiresAt is when the cluster's reaper deletes the sandbox.
	ExpiresAt time.Time
}

// Deploy creates or updates a sandbox: namespace, tenants, images, secrets
// and the release, in that order. It is safe to run again.
func Deploy(ctx context.Context, e *Env, o Options) (*Result, error) {
	s := o.Sandbox.DeepCopy()
	if err := core.ValidateName(s.Name); err != nil {
		return nil, fmt.Errorf("sandbox name: %w", err)
	}
	me, err := Me(ctx, e)
	if err != nil {
		return nil, err
	}
	c := e.Core.Cluster
	ns := project.Namespace(s.Name)
	prev, err := Get(ctx, e, s.Name)
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, err
	}
	// A sandbox is its creator's; an admin deploying it keeps it theirs.
	s.Spec.Owner = me
	if prev == nil {
		prev = &Record{}
	} else if prev.Sandbox != nil && prev.Sandbox.Spec.Owner != "" {
		if err := mayChange(ctx, e, s.Name, prev.Sandbox.Spec.Owner, "deploy"); err != nil {
			return nil, err
		}
		s.Spec.Owner = prev.Sandbox.Spec.Owner
	}
	if prev.Sandbox != nil && prev.Sandbox.Spec.Project != s.Spec.Project {
		return nil, fmt.Errorf("sandbox %s on %s runs project %q, not %q; give this one another name with --name, or delete that one first with `k8scmdr down %s`",
			s.Name, c.Name, prev.Sandbox.Spec.Project, s.Spec.Project, s.Name)
	}

	d := project.NewData(s.Name, s.Spec.Owner, c.Name, e.Core.Domain())
	d.Random = project.NewRandoms(prev.Randoms)
	if c.Status.HostedZoneID != "" {
		d.Gateway.Section = "https"
	}

	e.logf("→ namespace %s\n", ns)
	// The ttl counts from each deploy, so a sandbox in use stays. It is set
	// here first so the reaper leaves the sandbox alone while it deploys.
	expires := time.Now().Add(ttl(s)).UTC().Truncate(time.Second)
	if err := ensureNamespace(ctx, e, s, o.Project, expires); err != nil {
		return nil, err
	}
	if err := platform.ApplyNetworkPolicy(ctx, e.Core.Kube, ns, isolation(s.Name)); err != nil {
		return nil, fmt.Errorf("isolating namespace %s: %w", ns, err)
	}

	needs, err := project.Needs(o.Project, s, d)
	if err != nil {
		return nil, err
	}
	d.Tenant = map[string]map[string]string{}
	if len(needs.Tenant.Providers) > 0 {
		e.logf("→ tenant %s on %s\n", s.Name, strings.Join(needs.Tenant.Providers, ", "))
		rec, err := core.CreateTenant(ctx, e.Core, needs.Tenant)
		if err != nil {
			return nil, err
		}
		d.Tenant = needs.TenantData(rec)
		for _, t := range d.Tenant {
			data := maps.Clone(t)
			delete(data, "secret")
			if err := applySecret(ctx, e, ns, t["secret"], data); err != nil {
				return nil, err
			}
		}
	}

	images, err := buildImages(ctx, e, o, s, prev, d.Registry)
	if err != nil {
		return nil, err
	}
	d.Images = map[string]project.Image{}
	for n, i := range images {
		d.Images[n] = project.Image{Repository: i.Repository, Tag: i.Tag}
	}

	plan, err := project.Prepare(ctx, e.Fetcher, project.Input{Sandbox: s, SandboxDir: o.SandboxDir, Project: o.Project, Data: d})
	if err != nil {
		return nil, err
	}
	// The same check as `render`, before anything is applied: a chart that
	// writes outside its namespace fails here, not half way through.
	r, err := project.Render(ctx, plan)
	if err != nil {
		return nil, err
	}
	if probs := project.Check(r, ns, e.Scope); len(probs) > 0 {
		var b strings.Builder
		for _, p := range probs {
			fmt.Fprintf(&b, "\n  - %s", p)
		}
		return nil, fmt.Errorf("%s cannot run as a namespace sandbox:%s\n(nothing was installed; `k8scmdr render` shows the same check)", plan.Release, b.String())
	}
	dc, err := dynamic.NewForConfig(e.Core.Config)
	if err != nil {
		return nil, err
	}
	if err := hostnamesFree(ctx, dc, ns, r); err != nil {
		return nil, err
	}
	clusterObjs := recordedObjects(r, e.Scope)
	for _, name := range slices.Sorted(maps.Keys(plan.Secrets)) {
		if err := applySecret(ctx, e, ns, name, plan.Secrets[name]); err != nil {
			return nil, err
		}
	}
	// Keep generated values before installing, so a failed install that
	// is retried gets the same passwords its volumes already hold.
	rec := &Record{Sandbox: s, SandboxDir: o.SandboxDir, Randoms: d.Random.Values(), Images: images, Release: plan.Release, DeployedAt: prev.DeployedAt, ClusterScoped: clusterObjs}
	if err := save(ctx, e, ns, rec); err != nil {
		return nil, err
	}

	e.logf("→ helm upgrade --install %s (%s), with its hooks\n", plan.Release, plan.Chart.Describe())
	start := time.Now()
	err = e.Core.Helm.ApplyRelease(ctx, platform.Release{
		Name: plan.Release, Namespace: ns, Chart: plan.Chart.Chart, Values: plan.Values,
		PostRenderer: plan.PostRenderer(), Timeout: InstallTimeout, HooksOnly: true,
	})
	if err != nil {
		if ce := explainConflict(err, s.Name); ce != nil {
			return nil, fmt.Errorf("installing %s: %w", plan.Release, ce)
		}
		return nil, fmt.Errorf("installing %s: %w (see `k8scmdr status %s`)", plan.Release, err, s.Name)
	}
	if err := isolateOwned(ctx, e, s.Name); err != nil {
		return nil, err
	}
	e.logf("→ waiting up to %s for its workloads\n", InstallTimeout-time.Since(start).Round(time.Second))
	if err := WaitReady(ctx, e, s.Name, InstallTimeout-time.Since(start)); err != nil {
		return nil, err
	}
	e.logf("✓ %s ready after %s\n", plan.Release, time.Since(start).Round(time.Second))
	rec.DeployedAt = time.Now().UTC()
	if err := save(ctx, e, ns, rec); err != nil {
		return nil, err
	}
	urls, err := URLs(ctx, e, s.Name)
	if err != nil {
		return nil, err
	}
	// Stamp the expiry again now that it is up: the ttl is time to use the
	// sandbox, not time spent building and installing it. The stamp at the
	// start only keeps the reaper away while a deploy runs.
	if at, err := Extend(ctx, e, s.Name, ttl(s)); err == nil {
		expires = at
	} else {
		e.logf("  could not restart the ttl: %v\n", err)
	}
	// Every deploy pushes new tags, and the registry's volume is fixed.
	if !maps.Equal(prev.Images, images) {
		if err := pruneImages(ctx, e, prev.Images, images); err != nil {
			e.logf("  could not delete the images this deploy replaced: %v\n", err)
		}
	}
	res := &Result{Namespace: ns, Release: plan.Release, URLs: urls, Images: images, ExpiresAt: expires}
	if slices.Contains(needs.Tenant.Providers, "dex") {
		if email, pw, err := core.DexAdmin(ctx, e.Core); err == nil {
			res.Login = []string{email, pw}
		}
	}
	return res, nil
}

// buildImages builds what the sandbox asks for, or reuses the last push.
func buildImages(ctx context.Context, e *Env, o Options, s *v1alpha1.Sandbox, prev *Record, registry string) (map[string]build.Image, error) {
	out := map[string]build.Image{}
	if len(s.Spec.Build) == 0 {
		return out, nil
	}
	defs := map[string]v1alpha1.ImageBuild{}
	if o.Project != nil {
		for _, i := range o.Project.Project.Spec.Images {
			defs[i.Name] = i
		}
	}
	var todo []v1alpha1.ImageBuild
	for _, b := range s.Spec.Build {
		img := merged(defs[b.Name], b)
		reuse := o.NoBuild || (len(o.Only) > 0 && !slices.Contains(o.Only, b.Name))
		if p, ok := prev.Images[b.Name]; ok && reuse {
			out[b.Name] = p
			continue
		}
		if reuse && o.NoBuild {
			return nil, fmt.Errorf("image %s has never been built for %s; deploy without --no-build once", b.Name, s.Name)
		}
		todo = append(todo, img)
	}
	if len(todo) == 0 {
		return out, nil
	}
	src, err := sourceDir(s, o.SandboxDir)
	if err != nil {
		return nil, err
	}
	log := &lockedWriter{w: e.Log}
	logf := func(format string, a ...any) { fmt.Fprintf(log, format, a...) }
	b := &build.Builder{Source: src, Repo: registry + "/" + s.Name, Log: log, Tool: o.Builder}
	tag := build.Tag(ctx, src)
	for _, img := range todo {
		if err := b.Prepare(ctx, img); err != nil {
			return nil, err
		}
	}
	var mu sync.Mutex
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(maxBuilds)
	for _, img := range todo {
		g.Go(func() error {
			logf("→ building %s from %s (tag %s)\n", img.Name, src, tag)
			start := time.Now()
			got, err := b.Build(gctx, img, tag)
			if err != nil {
				return err
			}
			logf("✓ pushed %s (%s)\n", got.Ref(), time.Since(start).Round(time.Second))
			mu.Lock()
			defer mu.Unlock()
			out[img.Name] = got
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return out, nil
}

// maxBuilds is how many images build at once: they share this machine's
// CPU and its uplink to the registry.
const maxBuilds = 3

// lockedWriter lets builds running at once share one log.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.w == nil {
		return len(b), nil
	}
	return l.w.Write(b)
}

// merged fills a Sandbox's build entry from the Project's definition.
func merged(def, b v1alpha1.ImageBuild) v1alpha1.ImageBuild {
	out := def
	out.Name = b.Name
	if b.Context != "" || b.Ko != nil {
		out.Context, out.Dockerfile, out.Ko = b.Context, b.Dockerfile, b.Ko
	}
	if len(b.Prepare) > 0 {
		out.Prepare = b.Prepare
	}
	if b.Match != "" {
		out.Match = b.Match
	}
	return out
}

// sourceDir is the local checkout images build from: the Sandbox's source
// (or chart source) path.
func sourceDir(s *v1alpha1.Sandbox, base string) (string, error) {
	var p string
	switch {
	case s.Spec.Source != nil && s.Spec.Source.Path != "":
		p = s.Spec.Source.Path
	case s.Spec.Chart != nil && s.Spec.Chart.Source.Path != "":
		p = s.Spec.Chart.Source.Path
	default:
		return "", errors.New("images build from a local checkout: give --source DIR (or spec.source.path), or deploy with --no-build")
	}
	return project.ResolvePath(p, base)
}

func ensureNamespace(ctx context.Context, e *Env, s *v1alpha1.Sandbox, p *project.Entry, expires time.Time) error {
	labels := map[string]string{
		LabelSandbox: s.Name,
		LabelOwner:   labelValue(s.Spec.Owner),
		labelManaged: "k8scmdr",
	}
	if p != nil {
		labels[LabelProject] = p.Project.Name
	}
	ann := map[string]string{AnnotationExpiresAt: expires.Format(time.RFC3339)}
	nss := e.Core.Kube.CoreV1().Namespaces()
	name := project.Namespace(s.Name)
	cur, err := nss.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = nss.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels, Annotations: ann}}, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	if cur.Status.Phase == corev1.NamespaceTerminating {
		return fmt.Errorf("namespace %s is still being deleted; try again in a minute", name)
	}
	if cur.Labels[LabelSandbox] != s.Name {
		return fmt.Errorf("namespace %s exists and is not k8scmdr's sandbox %s", name, s.Name)
	}
	if cur.Labels == nil {
		cur.Labels = map[string]string{}
	}
	maps.Copy(cur.Labels, labels)
	if cur.Annotations == nil {
		cur.Annotations = map[string]string{}
	}
	maps.Copy(cur.Annotations, ann)
	_, err = nss.Update(ctx, cur, metav1.UpdateOptions{})
	return err
}

func ttl(s *v1alpha1.Sandbox) time.Duration {
	if s.Spec.TTL != nil && s.Spec.TTL.Duration > 0 {
		return s.Spec.TTL.Duration
	}
	return DefaultTTL
}

// ExpiresAt reads a sandbox namespace's expiry; zero means none.
func ExpiresAt(ns *corev1.Namespace) time.Time {
	t, _ := time.Parse(time.RFC3339, ns.Annotations[AnnotationExpiresAt])
	return t
}

// Expiry reads when a sandbox expires; zero means never.
func Expiry(ctx context.Context, e *Env, name string) (time.Time, error) {
	ns, err := e.Core.Kube.CoreV1().Namespaces().Get(ctx, project.Namespace(name), metav1.GetOptions{})
	if err != nil {
		return time.Time{}, err
	}
	return ExpiresAt(ns), nil
}

// Extend sets a sandbox to expire d from now.
func Extend(ctx context.Context, e *Env, name string, d time.Duration) (time.Time, error) {
	nss := e.Core.Kube.CoreV1().Namespaces()
	ns, err := nss.Get(ctx, project.Namespace(name), metav1.GetOptions{})
	if err != nil {
		return time.Time{}, err
	}
	if ns.Labels[LabelSandbox] != name {
		return time.Time{}, fmt.Errorf("namespace %s is not k8scmdr's sandbox %s", ns.Name, name)
	}
	if err := mayChange(ctx, e, name, ns.Labels[LabelOwner], "extend"); err != nil {
		return time.Time{}, err
	}
	at := time.Now().Add(d).UTC().Truncate(time.Second)
	if ns.Annotations == nil {
		ns.Annotations = map[string]string{}
	}
	ns.Annotations[AnnotationExpiresAt] = at.Format(time.RFC3339)
	_, err = nss.Update(ctx, ns, metav1.UpdateOptions{})
	return at, err
}

// labelValue makes s fit a label value.
func labelValue(s string) string { return project.LabelValue(s) }

func applySecret(ctx context.Context, e *Env, ns, name string, data map[string]string) error {
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: map[string]string{labelManaged: "k8scmdr"}},
		StringData: data,
	}
	secrets := e.Core.Kube.CoreV1().Secrets(ns)
	cur, err := secrets.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = secrets.Create(ctx, sec, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	cur.Data = nil
	cur.StringData = data
	_, err = secrets.Update(ctx, cur, metav1.UpdateOptions{})
	return err
}

func save(ctx context.Context, e *Env, ns string, r *Record) error {
	spec, err := yaml.Marshal(r.Sandbox)
	if err != nil {
		return err
	}
	randoms, _ := json.Marshal(r.Randoms)
	images, _ := json.Marshal(r.Images)
	cluster, _ := json.Marshal(r.ClusterScoped)
	data := map[string]string{
		"sandbox.yaml":       string(spec),
		"sandboxDir":         r.SandboxDir,
		"randoms.json":       string(randoms),
		"images.json":        string(images),
		"release":            r.Release,
		"clusterScoped.json": string(cluster),
	}
	if !r.DeployedAt.IsZero() {
		data["deployedAt"] = r.DeployedAt.Format(time.RFC3339)
	}
	return applySecret(ctx, e, ns, RecordName, data)
}

// Get reads a sandbox's record; a NotFound error means there is none.
func Get(ctx context.Context, e *Env, name string) (*Record, error) {
	sec, err := e.Core.Kube.CoreV1().Secrets(project.Namespace(name)).Get(ctx, RecordName, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	return parseRecord(sec.Data)
}

func parseRecord(data map[string][]byte) (*Record, error) {
	r := &Record{SandboxDir: string(data["sandboxDir"]), Release: string(data["release"])}
	r.Sandbox = &v1alpha1.Sandbox{}
	if err := yaml.Unmarshal(data["sandbox.yaml"], r.Sandbox); err != nil {
		return nil, fmt.Errorf("sandbox record: %w", err)
	}
	if b := data["randoms.json"]; len(b) > 0 {
		if err := json.Unmarshal(b, &r.Randoms); err != nil {
			return nil, err
		}
	}
	if b := data["images.json"]; len(b) > 0 {
		if err := json.Unmarshal(b, &r.Images); err != nil {
			return nil, err
		}
	}
	if b := data["clusterScoped.json"]; len(b) > 0 {
		if err := json.Unmarshal(b, &r.ClusterScoped); err != nil {
			return nil, err
		}
	}
	if t, err := time.Parse(time.RFC3339, string(data["deployedAt"])); err == nil {
		r.DeployedAt = t
	}
	return r, nil
}

var httpRoutes = schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}

// claimingRoutes are the route kinds whose hostnames another namespace may
// already claim on the shared gateway.
var claimingRoutes = []schema.GroupVersionResource{
	httpRoutes,
	{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "grpcroutes"},
}

// hostnamesFree refuses a deploy whose routes claim a hostname a route in
// another namespace already has: the gateway would split traffic between
// them, or pick one, and nothing else would notice. Sandbox names share
// *.<cluster>.<zone> with apps deployed outside sandboxes.
func hostnamesFree(ctx context.Context, dc dynamic.Interface, ns string, r *project.Rendered) error {
	mine, err := project.Hostnames(r)
	if err != nil || len(mine) == 0 {
		return err
	}
	var clashes []string
	for _, gvr := range claimingRoutes {
		list, err := dc.Resource(gvr).List(ctx, metav1.ListOptions{})
		if apierrors.IsNotFound(err) {
			continue // the cluster does not serve this kind
		}
		if err != nil {
			return fmt.Errorf("listing %s to check hostnames: %w", gvr.Resource, err)
		}
		for _, rt := range list.Items {
			if rt.GetNamespace() == ns {
				continue
			}
			hosts, _, _ := unstructuredStrings(rt.Object, "spec", "hostnames")
			for _, h := range hosts {
				if slices.Contains(mine, h) {
					clashes = append(clashes, fmt.Sprintf("%s (%s %s/%s)", h, rt.GetKind(), rt.GetNamespace(), rt.GetName()))
				}
			}
		}
	}
	if len(clashes) > 0 {
		slices.Sort(clashes)
		return fmt.Errorf("hostnames already taken on this cluster: %s\n(nothing was installed. If the hostname comes from the sandbox's name, pick another with --name; if the chart or manifests set it, change it there)", strings.Join(clashes, ", "))
	}
	return nil
}

// URLs are the sandbox's HTTPRoute hostnames, https once the cluster has
// its certificate.
func URLs(ctx context.Context, e *Env, name string) ([]string, error) {
	dc, err := e.dyn()
	if err != nil {
		return nil, err
	}
	list, err := dc.Resource(httpRoutes).Namespace(project.Namespace(name)).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	scheme := "http"
	if e.Core.Cluster.Status.HostedZoneID != "" {
		scheme = "https"
	}
	seen := map[string]bool{}
	var out []string
	for _, r := range list.Items {
		hosts, _, _ := unstructuredStrings(r.Object, "spec", "hostnames")
		for _, h := range hosts {
			if !seen[h] {
				seen[h] = true
				out = append(out, scheme+"://"+h)
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

func unstructuredStrings(obj map[string]any, path ...string) ([]string, bool, error) {
	var cur any = obj
	for _, p := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false, nil
		}
		cur = m[p]
	}
	list, ok := cur.([]any)
	if !ok {
		return nil, false, nil
	}
	var out []string
	for _, v := range list {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out, true, nil
}

// Down removes a sandbox in order: its HTTPRoutes (so nothing reaches it
// part-way), its release (which removes the cluster-scoped objects it made
// and stops whatever creates namespaces), the images it pushed, the
// namespaces it owns beyond its own, its tenant on the core, then its own
// namespace and with it every volume.
//
// If the release will not uninstall and it made cluster-scoped objects,
// Down stops there: deleting the namespace would leave them behind. The
// reaper tries again on its next sweep.
func Down(ctx context.Context, e *Env, name string) error {
	if err := core.ValidateName(name); err != nil {
		return err
	}
	ns := project.Namespace(name)
	cur, err := e.Core.Kube.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		// Without its namespace nothing proves a tenant or a labelled
		// namespace of that name was this sandbox's, so nothing is touched.
		return fmt.Errorf("no sandbox %s on %s (`k8scmdr ls` lists them); a core tenant of that name is removed with `k8scmdr tenant delete %s -c %s`", name, e.Core.Cluster.Name, name, e.Core.Cluster.Name)
	case err != nil:
		return err
	case cur.Labels[LabelSandbox] != name:
		return fmt.Errorf("namespace %s is not k8scmdr's sandbox %s", ns, name)
	default:
		if err := mayChange(ctx, e, name, cur.Labels[LabelOwner], "delete"); err != nil {
			return err
		}
		e.logf("→ deleting %s's routes\n", name)
		if err := deleteRoutes(ctx, e, ns); err != nil {
			return err
		}
		if err := downRelease(ctx, e, name, ns); err != nil {
			return err
		}
	}
	if err := downOwned(ctx, e, name, cur); err != nil {
		return err
	}
	e.logf("→ deleting tenant %s\n", name)
	if err := core.DeleteTenant(ctx, e.Core, name); err != nil {
		return err
	}
	e.logf("→ deleting namespace %s\n", ns)
	return deleteNamespace(ctx, e, ns)
}

// downRelease uninstalls the sandbox's release and deletes its images.
func downRelease(ctx context.Context, e *Env, name, ns string) error {
	rec, err := Get(ctx, e, name)
	if apierrors.IsNotFound(err) {
		e.logf("  no record, so no release or images to delete\n")
		return nil
	}
	if err != nil {
		return err
	}
	if rec.Release != "" {
		e.logf("→ helm uninstall %s\n", rec.Release)
		if err := e.uninstall(ctx, rec.Release, ns); err != nil {
			if len(rec.ClusterScoped) > 0 {
				return fmt.Errorf("uninstalling %s: %w\n(%d cluster-scoped object(s) belong to it, so the namespace is kept until it is gone)", rec.Release, err, len(rec.ClusterScoped))
			}
			e.logf("  uninstall: %v (deleting the namespace anyway)\n", err)
		} else if len(rec.ClusterScoped) > 0 {
			// A chart can keep an object with helm.sh/resource-policy: keep.
			if left, err := clusterObjects(ctx, e, name, rec.ClusterScoped); err != nil {
				e.logf("  could not check for cluster-scoped leftovers: %v\n", err)
			} else {
				for _, o := range left {
					e.logf("  left behind: %s %s (the chart keeps it)\n", o.Kind, o.Name)
				}
			}
		}
	}
	if len(rec.Images) > 0 {
		e.logf("→ deleting %d image(s) from the registry\n", len(rec.Images))
		if err := deleteImages(ctx, e, rec.Images); err != nil {
			// The registry is a cache: a leftover image costs disk, not
			// correctness, so it does not stop the teardown.
			e.logf("  images: %v\n", err)
		}
	}
	return nil
}

func deleteRoutes(ctx context.Context, e *Env, ns string) error {
	dc, err := e.dyn()
	if err != nil {
		return err
	}
	err = dc.Resource(httpRoutes).Namespace(ns).DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

func deleteNamespace(ctx context.Context, e *Env, ns string) error {
	return deleteNamespaceUID(ctx, e, ns, nil)
}

// deleteNamespaceUID deletes ns, only if it is still the namespace with the
// UID in pre (when given), and waits for it to go.
func deleteNamespaceUID(ctx context.Context, e *Env, ns string, pre *metav1.Preconditions) error {
	nss := e.Core.Kube.CoreV1().Namespaces()
	err := nss.Delete(ctx, ns, metav1.DeleteOptions{Preconditions: pre})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	deadline := time.Now().Add(5 * time.Minute)
	for time.Now().Before(deadline) {
		if _, err := nss.Get(ctx, ns, metav1.GetOptions{}); apierrors.IsNotFound(err) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	return fmt.Errorf("namespace %s is still terminating after 5 minutes", ns)
}

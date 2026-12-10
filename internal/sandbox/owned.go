package sandbox

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/restmapper"

	"github.com/Nodstuff/k8scmdr/internal/core"
	"github.com/Nodstuff/k8scmdr/internal/platform"
	"github.com/Nodstuff/k8scmdr/internal/project"
)

// ClusterObject is a cluster-scoped object a sandbox's release made.
type ClusterObject struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
}

// OwnedNamespace is a namespace labelled k8scmdr.dev/sandbox=<sandbox>
// beyond the sandbox's own.
type OwnedNamespace struct {
	Name        string
	Owner       string
	Terminating bool
	// Keep says why `down` leaves the namespace alone; empty means it
	// deletes it.
	Keep string
}

// IsSandbox says whether ns is a sandbox's own namespace, as opposed to one
// that only carries the sandbox's label.
func IsSandbox(ns *corev1.Namespace) bool {
	name := ns.Labels[LabelSandbox]
	return name != "" && ns.Name == project.Namespace(name)
}

// reservedReason says why a sandbox can never own the namespace name, or "".
func reservedReason(name string) string {
	switch {
	case platform.OwnsNamespace(name), name == core.Namespace:
		return "a system or platform namespace"
	case strings.HasPrefix(name, "sbx-"):
		return "a sandbox's own namespace"
	}
	return ""
}

// selectOwned picks the namespaces among nss that carry sandbox name's label
// and are not its own, and decides which may be deleted with it. own is the
// sandbox's namespace; nil when the sandbox does not exist, which leaves
// every one of them alone.
//
// A namespace is deleted only when all of these hold:
//   - it is not reserved: kube-*, default, k8scmdr's and its add-ons'
//     namespaces, or any sbx-* namespace;
//   - its k8scmdr.dev/owner label is absent or equals the sandbox's owner;
//   - it was not created before the sandbox, so labelling an existing
//     namespace cannot hand it to a sandbox.
func selectOwned(nss []corev1.Namespace, name string, own *corev1.Namespace) []OwnedNamespace {
	var out []OwnedNamespace
	for i := range nss {
		ns := &nss[i]
		if ns.Labels[LabelSandbox] != name || ns.Name == project.Namespace(name) {
			continue
		}
		o := OwnedNamespace{Name: ns.Name, Owner: ns.Labels[LabelOwner], Terminating: ns.Status.Phase == corev1.NamespaceTerminating}
		switch {
		case reservedReason(ns.Name) != "":
			o.Keep = reservedReason(ns.Name)
		case own == nil:
			o.Keep = fmt.Sprintf("sandbox %s does not exist", name)
		case o.Owner != "" && o.Owner != own.Labels[LabelOwner]:
			o.Keep = fmt.Sprintf("it belongs to %s, not to %s", o.Owner, orNone(own.Labels[LabelOwner]))
		case ns.CreationTimestamp.Before(&own.CreationTimestamp):
			o.Keep = "it is older than the sandbox"
		}
		out = append(out, o)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func orNone(s string) string {
	if s == "" {
		return "no owner"
	}
	return s
}

// OrphansOf picks the orphans out of a list of labelled namespaces.
func OrphansOf(nss []corev1.Namespace) []OwnedNamespace {
	live := map[string]bool{}
	for i := range nss {
		if IsSandbox(&nss[i]) {
			live[nss[i].Labels[LabelSandbox]] = true
		}
	}
	var out []OwnedNamespace
	for _, name := range labelled(nss) {
		if !live[name] {
			out = append(out, selectOwned(nss, name, nil)...)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// labelled are the distinct sandbox names nss are labelled for.
func labelled(nss []corev1.Namespace) []string {
	var names []string
	for i := range nss {
		if n := nss[i].Labels[LabelSandbox]; n != "" && !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	return names
}

// owned lists the namespaces labelled for sandbox name beyond its own.
func owned(ctx context.Context, e *Env, name string, own *corev1.Namespace) ([]OwnedNamespace, []corev1.Namespace, error) {
	l, err := e.Core.Kube.CoreV1().Namespaces().List(ctx, metav1.ListOptions{LabelSelector: LabelSandbox + "=" + name})
	if err != nil {
		return nil, nil, err
	}
	return selectOwned(l.Items, name, own), l.Items, nil
}

// downOwned deletes the namespaces the sandbox owns beyond its own, and
// reports the ones it leaves. The release is already uninstalled, so
// whatever made them is gone.
func downOwned(ctx context.Context, e *Env, name string, own *corev1.Namespace) error {
	sel, items, err := owned(ctx, e, name, own)
	if err != nil {
		return err
	}
	uids := map[string]*metav1.Preconditions{}
	for i := range items {
		uid := items[i].UID
		uids[items[i].Name] = &metav1.Preconditions{UID: &uid}
	}
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for _, o := range sel {
		if o.Keep != "" {
			e.logf("  leaving namespace %s: %s\n", o.Name, o.Keep)
			continue
		}
		e.logf("→ deleting namespace %s, which %s owns\n", o.Name, name)
		wg.Go(func() {
			err := deleteNamespaceUID(ctx, e, o.Name, uids[o.Name])
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, fmt.Errorf("namespace %s: %w", o.Name, err))
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// Extras is what a sandbox owns outside its own namespace.
type Extras struct {
	// Namespaces are those labelled for the sandbox beyond its own.
	Namespaces []OwnedNamespace
	// Objects are the cluster-scoped objects its release made that still
	// carry its label.
	Objects []ClusterObject
}

// Owned reads what a sandbox owns outside its own namespace. A failure to
// read one part leaves the other in place and is returned with it.
func Owned(ctx context.Context, e *Env, name string) (*Extras, error) {
	x := &Extras{}
	var errs []error
	own, err := e.Core.Kube.CoreV1().Namespaces().Get(ctx, project.Namespace(name), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		own = nil
	} else if err != nil {
		return x, err
	}
	if x.Namespaces, _, err = owned(ctx, e, name, own); err != nil {
		errs = append(errs, err)
	}
	rec, err := Get(ctx, e, name)
	if err == nil && len(rec.ClusterScoped) > 0 {
		if x.Objects, err = clusterObjects(ctx, e, name, rec.ClusterScoped); err != nil {
			errs = append(errs, err)
		}
	}
	return x, errors.Join(errs...)
}

// clusterObjects finds, among the kinds in want, the objects labelled for
// the sandbox.
func clusterObjects(ctx context.Context, e *Env, name string, want []ClusterObject) ([]ClusterObject, error) {
	dc, err := e.dyn()
	if err != nil {
		return nil, err
	}
	m, err := e.mapper()
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []ClusterObject
	var errs []error
	for _, w := range want {
		if seen[w.APIVersion+"/"+w.Kind] {
			continue
		}
		seen[w.APIVersion+"/"+w.Kind] = true
		gv, err := schema.ParseGroupVersion(w.APIVersion)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		mp, err := m.RESTMapping(schema.GroupKind{Group: gv.Group, Kind: w.Kind}, gv.Version)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", w.Kind, err))
			continue
		}
		l, err := dc.Resource(mp.Resource).List(ctx, metav1.ListOptions{LabelSelector: LabelSandbox + "=" + name})
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", w.Kind, err))
			continue
		}
		for _, it := range l.Items {
			out = append(out, ClusterObject{APIVersion: w.APIVersion, Kind: w.Kind, Name: it.GetName()})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Kind+"/"+out[i].Name < out[j].Kind+"/"+out[j].Name
	})
	return out, errors.Join(errs...)
}

func (e *Env) dyn() (dynamic.Interface, error) {
	if e.Dynamic != nil {
		return e.Dynamic, nil
	}
	return dynamic.NewForConfig(e.Core.Config)
}

func (e *Env) mapper() (meta.RESTMapper, error) {
	if e.Mapper != nil {
		return e.Mapper, nil
	}
	dc, err := discovery.NewDiscoveryClientForConfig(e.Core.Config)
	if err != nil {
		return nil, err
	}
	return restmapper.NewDeferredDiscoveryRESTMapper(memory.NewMemCacheClient(dc)), nil
}

// uninstall removes a release; a missing release is not an error.
func (e *Env) uninstall(ctx context.Context, name, ns string) error {
	switch {
	case e.Uninstall != nil:
		return e.Uninstall(ctx, name, ns)
	case e.Core.Helm != nil:
		return e.Core.Helm.Uninstall(ctx, name, ns)
	}
	return nil
}

// recordedObjects are the cluster-scoped objects of a render that the
// Project allows, as kept in the sandbox's record.
func recordedObjects(r *project.Rendered, scope project.Scope) []ClusterObject {
	var out []ClusterObject
	for _, o := range r.ClusterObjects(scope) {
		out = append(out, ClusterObject{APIVersion: o.APIVersion, Kind: o.Kind, Name: o.Name})
	}
	return out
}

// Helm's refusal to take over an object another release owns.
var (
	helmConflict = regexp.MustCompile(`(\w+) "([^"]*)" in namespace "[^"]*" exists and cannot be imported into the current release`)
	helmOther    = regexp.MustCompile(`key "meta\.helm\.sh/release-namespace" must equal "[^"]*": current value is "([^"]*)"`)
)

// explainConflict turns Helm's "exists and cannot be imported into the
// current release" into what happened and what to do, or returns nil when
// err is something else. Helm checks before it creates anything, so nothing
// of the release exists when this is the error.
func explainConflict(err error, sandbox string) error {
	m := helmConflict.FindStringSubmatch(err.Error())
	if m == nil {
		return nil
	}
	kind, obj := m[1], m[2]
	if o := helmOther.FindStringSubmatch(err.Error()); o != nil {
		who := "a release in namespace " + o[1]
		if s, ok := strings.CutPrefix(o[1], "sbx-"); ok {
			who = fmt.Sprintf("sandbox %s (namespace %s)", s, o[1])
		}
		return fmt.Errorf("%s %q already belongs to %s, so sandbox %s cannot install it.\n"+
			"A cluster-scoped object is shared by the whole cluster: the chart must name it for each sandbox, "+
			"for example with {{ .Release.Namespace }} (the release name is the Project's, the same in every sandbox). Nothing was installed",
			kind, obj, who, sandbox)
	}
	return fmt.Errorf("%s %q already exists and is not part of a Helm release, so it cannot be taken over.\n"+
		"Delete it if nothing uses it, or give the chart's copy a different name. Nothing was installed", kind, obj)
}

package project

import (
	"bytes"
	"maps"
	"path"
	"slices"
	"strings"

	"helm.sh/helm/v4/pkg/postrenderer"
	"sigs.k8s.io/kustomize/kyaml/kio"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

const (
	// LabelSandbox and LabelOwner mark everything k8scmdr creates for a
	// sandbox outside its own namespace: namespaces the app makes, and the
	// cluster-scoped objects the Project allows.
	LabelSandbox = "k8scmdr.dev/sandbox"
	LabelOwner   = "k8scmdr.dev/owner"
)

// LabelValue makes s fit a label value.
func LabelValue(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	out := b.String()
	if len(out) > 63 {
		out = out[:63]
	}
	return strings.Trim(out, "-_.")
}

// SandboxLabels are the labels on a sandbox's cluster-scoped objects. The
// owner label is left out when there is no owner.
func SandboxLabels(sandbox, owner string) map[string]string {
	l := map[string]string{LabelSandbox: sandbox}
	if o := LabelValue(owner); o != "" {
		l[LabelOwner] = o
	}
	return l
}

// matches reports whether kind and name are picked by sel. The selector's
// name may use the glob characters * and ?.
func matches(sel v1alpha1.ObjectSelector, kind, name string) bool {
	if sel.Kind != kind {
		return false
	}
	if sel.Name == "" || sel.Name == name {
		return true
	}
	ok, err := path.Match(sel.Name, name)
	return err == nil && ok
}

// Allowed reports whether the Project lists a cluster-scoped kind and name.
func (r *Rendered) Allowed(kind, name string) bool {
	return slices.ContainsFunc(r.Allow, func(s v1alpha1.ObjectSelector) bool { return matches(s, kind, name) })
}

// ClusterObjects are the rendered objects that are cluster-scoped, as scope
// says (nil: StaticScope), and that the Project allows. Check refuses the
// rest.
func (r *Rendered) ClusterObjects(scope Scope) []Object {
	if scope == nil {
		scope = StaticScope
	}
	var out []Object
	for _, o := range r.Objects {
		if namespaced, known := scope(o.APIVersion, o.Kind); known && !namespaced && r.Allowed(o.Kind, o.Name) {
			out = append(out, o)
		}
	}
	return out
}

// labeller is a post-renderer that labels the cluster-scoped objects the
// Project allows with the sandbox and its owner, so `status` can find them.
// It labels by the allowlist, not by kind: an entry is a cluster-scoped
// kind.
type labeller struct {
	allow  []v1alpha1.ObjectSelector
	labels map[string]string
}

func (l *labeller) Run(in *bytes.Buffer) (*bytes.Buffer, error) {
	nodes, err := kio.ParseAll(in.String())
	if err != nil {
		return nil, err
	}
	for _, n := range nodes {
		kind, name := n.GetKind(), n.GetName()
		if !slices.ContainsFunc(l.allow, func(s v1alpha1.ObjectSelector) bool { return matches(s, kind, name) }) {
			continue
		}
		merged := maps.Clone(n.GetLabels())
		if merged == nil {
			merged = map[string]string{}
		}
		maps.Copy(merged, l.labels)
		if err := n.SetLabels(merged); err != nil {
			return nil, err
		}
	}
	out, err := kio.StringAll(nodes)
	if err != nil {
		return nil, err
	}
	return bytes.NewBufferString(out), nil
}

// chain runs post-renderers in order.
type chain []postrenderer.PostRenderer

func (c chain) Run(in *bytes.Buffer) (*bytes.Buffer, error) {
	var err error
	for _, p := range c {
		if in, err = p.Run(in); err != nil {
			return nil, err
		}
	}
	return in, nil
}

// postRenderer runs the drop rules, then the labels, and is nil when
// neither applies. drop is shared with Render, which reports what it removed.
func (p *Plan) postRenderer(drop *dropper) postrenderer.PostRenderer {
	var c chain
	if len(p.Drop) > 0 {
		c = append(c, drop)
	}
	if len(p.ClusterScoped) > 0 && len(p.Labels) > 0 {
		c = append(c, &labeller{allow: p.ClusterScoped, labels: p.Labels})
	}
	switch len(c) {
	case 0:
		return nil
	case 1:
		return c[0]
	}
	return c
}

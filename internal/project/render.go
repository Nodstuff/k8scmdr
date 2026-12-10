package project

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"sort"
	"strings"

	"helm.sh/helm/v4/pkg/action"
	chartapi "helm.sh/helm/v4/pkg/chart"
	chartv2 "helm.sh/helm/v4/pkg/chart/v2"
	"helm.sh/helm/v4/pkg/postrenderer"
	release "helm.sh/helm/v4/pkg/release/v1"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/kustomize/kyaml/kio"
	kyaml "sigs.k8s.io/kustomize/kyaml/yaml"
	"sigs.k8s.io/yaml"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

func chartAccessor(ch chartapi.Charter) (chartapi.Accessor, error) {
	return chartapi.NewAccessor(ch)
}

// Object is one rendered resource.
type Object struct {
	APIVersion string
	Kind       string
	Name       string
	// Namespace is as written in the manifest; empty means the release's.
	Namespace string
	// Source is the template that produced it.
	Source string
	Hook   bool
}

// Rendered is a plan's manifests.
type Rendered struct {
	// Manifest is every resource, hooks last, as `helm template` prints them.
	Manifest string
	Objects  []Object
	// Dropped are objects the Project's drop rules removed.
	Dropped []Object
	// UnusedDrops are drop rules that matched nothing: the chart changed, or
	// the rule is wrong.
	UnusedDrops []v1alpha1.ObjectSelector
	// CRDs are files in the chart's crds/ directories, which Helm installs
	// before anything else.
	CRDs []string
	// Allow is the Project's list of cluster-scoped objects the chart may
	// create; Check accepts rendered ones that match.
	Allow []v1alpha1.ObjectSelector
}

// Render templates the plan offline, as `helm template` does: no cluster is
// contacted and lookup returns nothing.
func Render(ctx context.Context, p *Plan) (*Rendered, error) {
	i := action.NewInstall(action.NewConfiguration())
	i.DryRunStrategy = action.DryRunClient
	i.ReleaseName = p.Release
	i.Namespace = p.Namespace
	i.Replace = true
	i.IncludeCRDs = false
	pr, drop := p.postRenderer()
	i.PostRenderer = pr
	ri, err := i.RunWithContext(ctx, p.Chart.Chart, p.Values)
	if err != nil {
		return nil, fmt.Errorf("rendering %s: %w", p.Release, err)
	}
	rel, ok := ri.(*release.Release)
	if !ok {
		return nil, fmt.Errorf("unexpected release type %T", ri)
	}
	out := &Rendered{Allow: p.ClusterScoped}
	var b strings.Builder
	b.WriteString(strings.TrimSpace(rel.Manifest))
	b.WriteString("\n")
	objs, err := parseObjects(rel.Manifest, false)
	if err != nil {
		return nil, err
	}
	out.Objects = objs
	for _, h := range rel.Hooks {
		fmt.Fprintf(&b, "---\n# Source: %s\n%s\n", h.Path, h.Manifest)
		hs, err := parseObjects("# Source: "+h.Path+"\n"+h.Manifest, true)
		if err != nil {
			return nil, err
		}
		out.Objects = append(out.Objects, hs...)
	}
	out.Manifest = b.String()
	if drop != nil {
		out.Dropped = drop.dropped
	}
	for _, r := range p.Drop {
		if !slices.ContainsFunc(out.Dropped, func(o Object) bool { return o.Kind == r.Kind && (r.Name == "" || r.Name == o.Name) }) {
			out.UnusedDrops = append(out.UnusedDrops, r)
		}
	}
	if c, ok := p.Chart.Chart.(*chartv2.Chart); ok {
		for _, crd := range c.CRDObjects() {
			out.CRDs = append(out.CRDs, crd.Filename)
		}
	}
	return out, nil
}

var sourceLine = regexp.MustCompile(`(?m)^# Source: (.+)$`)

// parseObjects splits a manifest into objects, remembering each one's
// template from Helm's "# Source:" comments.
func parseObjects(manifest string, hook bool) ([]Object, error) {
	r := utilyaml.NewYAMLReader(bufio.NewReader(strings.NewReader(manifest)))
	var out []Object
	for {
		doc, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		src := ""
		if m := sourceLine.FindSubmatch(doc); m != nil {
			src = string(m[1])
		}
		if isBlank(doc) {
			continue
		}
		var meta struct {
			APIVersion string `json:"apiVersion"`
			Kind       string `json:"kind"`
			Metadata   struct {
				Name      string `json:"name"`
				Namespace string `json:"namespace"`
			} `json:"metadata"`
		}
		if err := yaml.Unmarshal(doc, &meta); err != nil {
			return nil, fmt.Errorf("%s: %w", src, err)
		}
		if meta.Kind == "" {
			continue
		}
		out = append(out, Object{
			APIVersion: meta.APIVersion, Kind: meta.Kind, Name: meta.Metadata.Name,
			Namespace: meta.Metadata.Namespace, Source: src, Hook: hook,
		})
	}
	return out, nil
}

// Kinds counts objects by kind, sorted by kind.
func (r *Rendered) Kinds() []KindCount {
	m := map[string]int{}
	for _, o := range r.Objects {
		m[o.Kind]++
	}
	out := make([]KindCount, 0, len(m))
	for k, n := range m {
		out = append(out, KindCount{k, n})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Kind < out[j].Kind })
	return out
}

// KindCount is how many objects of one kind a render produced.
type KindCount struct {
	Kind  string
	Count int
}

// isBlank reports whether a YAML document holds only comments and space.
func isBlank(doc []byte) bool {
	for _, line := range bytes.Split(doc, []byte("\n")) {
		l := bytes.TrimSpace(line)
		if len(l) > 0 && l[0] != '#' && string(l) != "---" {
			return false
		}
	}
	return true
}

// dropper is a post-renderer that removes objects matching the Project's
// drop rules. Helm runs it on hooks and templates together, before install.
type dropper struct {
	rules   []v1alpha1.ObjectSelector
	dropped []Object
}

func (d *dropper) Run(in *bytes.Buffer) (*bytes.Buffer, error) {
	nodes, err := kio.ParseAll(in.String())
	if err != nil {
		return nil, err
	}
	var keep []*kyaml.RNode
	for _, n := range nodes {
		kind, name := n.GetKind(), n.GetName()
		if slices.ContainsFunc(d.rules, func(r v1alpha1.ObjectSelector) bool {
			return r.Kind == kind && (r.Name == "" || r.Name == name)
		}) {
			d.dropped = append(d.dropped, Object{APIVersion: n.GetApiVersion(), Kind: kind, Name: name, Namespace: n.GetNamespace()})
			continue
		}
		keep = append(keep, n)
	}
	out, err := kio.StringAll(keep)
	if err != nil {
		return nil, err
	}
	return bytes.NewBufferString(out), nil
}

// PostRenderer applies the plan's drop rules and cluster-scoped labels at
// install time, or is nil when there are none.
func (p *Plan) PostRenderer() postrenderer.PostRenderer {
	pr, _ := p.postRenderer()
	return pr
}

// postRenderer builds a fresh post-renderer for one install or render: the
// kustomize build, for a kustomize Project, then the drop rules, then the
// labels on allowed cluster-scoped objects. It also
// returns the dropper, which records what it removed; nil when there are no
// drop rules.
func (p *Plan) postRenderer() (postrenderer.PostRenderer, *dropper) {
	var steps chain
	if p.Chart != nil && p.Chart.Kustomize != "" {
		steps = append(steps, &kustomizer{dir: p.Chart.Kustomize, images: p.Images})
	}
	var drop *dropper
	if len(p.Drop) > 0 {
		drop = &dropper{rules: p.Drop}
		steps = append(steps, drop)
	}
	if len(p.ClusterScoped) > 0 && len(p.Labels) > 0 {
		steps = append(steps, &labeller{allow: p.ClusterScoped, labels: p.Labels})
	}
	switch len(steps) {
	case 0:
		return nil, nil
	case 1:
		return steps[0], drop
	}
	return steps, drop
}

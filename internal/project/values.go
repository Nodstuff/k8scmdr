package project

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"text/template"

	"helm.sh/helm/v4/pkg/chart/common/util"
	"sigs.k8s.io/yaml"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/platform"
	"github.com/Nodstuff/k8scmdr/internal/spec"
)

// Data is what a Project's values templates can read.
type Data struct {
	Sandbox SandboxData
	Cluster ClusterData
	// Registry is the cluster registry's host, such as registry.dev.sbx.example.com.
	Registry string
	// Tenant maps a core service (a key of the Project's core map) to the
	// tenant's connection details, plus secret: the name of the Secret in the
	// sandbox namespace that holds them. Services in own or main mode are
	// absent.
	Tenant map[string]map[string]string
	// Images maps a built image's name to where it was pushed.
	Images map[string]Image
	// Gateway is where the sandbox's HTTPRoutes attach.
	Gateway GatewayData
	// Random backs {{ random "name" }}. Nil makes fresh values.
	Random *Randoms
}

// Randoms hands out random values by name, the same value for the same name,
// so a sandbox keeps its generated passwords when it is deployed again.
type Randoms struct {
	mu sync.Mutex
	m  map[string]string
}

// NewRandoms starts from values an earlier deploy kept.
func NewRandoms(prev map[string]string) *Randoms {
	return &Randoms{m: maps.Clone(prev)}
}

// Get returns name's value, making one the first time: 52 base32 characters
// (about 260 bits), long enough for keys that need 32 bytes.
func (r *Randoms) Get(name string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.m == nil {
		r.m = map[string]string{}
	}
	if v, ok := r.m[name]; ok {
		return v
	}
	v := rand.Text() + rand.Text()
	r.m[name] = v
	return v
}

// Values returns every value handed out, to keep for the next deploy.
func (r *Randoms) Values() map[string]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.m)
}

// GatewayData names the cluster's shared Gateway listener.
type GatewayData struct {
	Name      string
	Namespace string
	// Section is the listener: http, or https once the cluster has TLS.
	Section string
}

// NewData describes sandbox name, owned by owner, on cluster with sandbox
// domain <cluster>.<zone>. Tenants and images are filled in later.
func NewData(name, owner, cluster, domain string) Data {
	return Data{
		Sandbox:  SandboxData{Name: name, Namespace: Namespace(name), Owner: owner},
		Cluster:  ClusterData{Name: cluster, Domain: domain},
		Registry: "registry." + domain,
		Gateway:  GatewayData{Name: platform.Gateway, Namespace: platform.Namespace, Section: "http"},
		Random:   NewRandoms(nil),
	}
}

// SandboxData describes the sandbox being rendered.
type SandboxData struct {
	Name      string
	Namespace string
	Owner     string
}

// ClusterData describes the cluster it runs on.
type ClusterData struct {
	Name string
	// Domain is <cluster>.<zone>: sandbox hostnames sit under it.
	Domain string
}

// Image is a pushed image.
type Image struct {
	Repository string
	Tag        string
}

// Host is the hostname for one of the sandbox's services:
// <sandbox>-<svc>.<cluster>.<zone>, or <sandbox>.<cluster>.<zone> for "".
func (d Data) Host(svc string) string {
	if svc == "" {
		return d.Sandbox.Name + "." + d.Cluster.Domain
	}
	return d.Sandbox.Name + "-" + svc + "." + d.Cluster.Domain
}

// Namespace is the namespace a sandbox runs in.
func Namespace(sandbox string) string { return "sbx-" + sandbox }

// TenantSecret is the Secret in the sandbox namespace that holds one core
// service's tenant details.
func TenantSecret(service string) string { return "k8scmdr-" + service }

// Layer is one step of the values, in the order they are merged.
type Layer struct {
	// Name says where the layer came from, such as "addon ui".
	Name   string
	Values map[string]any
}

// Plan is everything needed to install a sandbox's release.
type Plan struct {
	Release   string
	Namespace string
	Chart     *Chart
	// Values is every layer merged, before the chart's defaults.
	Values map[string]any
	Layers []Layer
	// Modes is the mode chosen for each core service the Project uses.
	Modes map[string]v1alpha1.CoreMode
	// Addons is every add-on turned on, required ones included, sorted.
	Addons []string
	// Toggles are the <x>.enabled paths set to true; each must exist in the
	// chart as a boolean.
	Toggles []string
	// Secrets to create in the namespace before install, rendered.
	Secrets map[string]map[string]string
	// Drop lists rendered objects to remove before install.
	Drop []v1alpha1.ObjectSelector
	// Images are the built images a kustomize Project's workloads are
	// pointed at. A Helm chart is pointed at them through Values instead.
	Images []ImageRewrite
	// ClusterScoped lists the cluster-scoped objects the chart may create.
	ClusterScoped []v1alpha1.ObjectSelector
	// Labels go on those objects: the sandbox and its owner.
	Labels map[string]string
}

// Input is a Sandbox and, unless it points straight at a chart, its Project.
type Input struct {
	Sandbox *v1alpha1.Sandbox
	// SandboxDir resolves a relative spec.chart.source.path.
	SandboxDir string
	Project    *Entry
	Data       Data
}

// Prepare fetches the chart and layers the values. It does not touch a
// cluster: tenants must already be in in.Data, or be placeholders.
func Prepare(ctx context.Context, f *Fetcher, in Input) (*Plan, error) {
	s := in.Sandbox
	p := &Plan{Namespace: Namespace(s.Name), Modes: map[string]v1alpha1.CoreMode{}}
	if in.Data.Random == nil {
		in.Data.Random = NewRandoms(nil)
	}

	var (
		ref  v1alpha1.ChartRef
		kref *v1alpha1.KustomizeRef
	)
	base := in.SandboxDir
	switch {
	case s.Spec.Chart != nil:
		ref = *s.Spec.Chart
	case in.Project != nil:
		proj := in.Project.Project
		if errs := spec.ValidateProject(proj); len(errs) > 0 {
			return nil, fmt.Errorf("project %s:\n  - %s", proj.Name, strings.Join(errs, "\n  - "))
		}
		base = in.Project.Dir
		p.Release = proj.Name
		p.ClusterScoped = proj.Spec.ClusterScoped
		if proj.Spec.Kustomize != nil {
			k := *proj.Spec.Kustomize
			if s.Spec.Source != nil {
				k.Source = *s.Spec.Source
				base = in.SandboxDir
			}
			kref = &k
			break
		}
		ref = *proj.Spec.Chart
		if s.Spec.Source != nil {
			ref.Source = *s.Spec.Source
			base = in.SandboxDir
		}
	default:
		return nil, fmt.Errorf("sandbox %s names project %q, which was not loaded", s.Name, s.Spec.Project)
	}
	var (
		ch  *Chart
		err error
	)
	if kref != nil {
		ch, err = f.Kustomization(ctx, p.Release, *kref, base)
	} else {
		ch, err = f.Chart(ctx, ref, base)
	}
	if err != nil {
		return nil, err
	}
	p.Chart = ch
	if p.Release == "" {
		ac, err := chartAccessor(ch.Chart)
		if err != nil {
			return nil, err
		}
		p.Release = ac.Name()
	}

	add := func(name string, v map[string]any) {
		if len(v) > 0 {
			p.Layers = append(p.Layers, Layer{Name: name, Values: v})
		}
	}
	for _, vf := range ref.ValuesFiles {
		if ch.Root == "" {
			return nil, fmt.Errorf("chart.valuesFiles needs a path or git source, not oci")
		}
		v, err := readValues(filepath.Join(ch.Root, vf))
		if err != nil {
			return nil, err
		}
		add("chart file "+vf, v)
	}
	if in.Project != nil {
		if err := p.projectLayers(in, add); err != nil {
			return nil, err
		}
	} else if err := p.chartLayers(in, add); err != nil {
		return nil, err
	}
	if err := p.imageLayer(in, add); err != nil {
		return nil, err
	}

	p.Labels = SandboxLabels(s.Name, in.Data.Sandbox.Owner)
	p.Values = map[string]any{}
	for _, l := range p.Layers {
		p.Values = merge(p.Values, l.Values)
	}
	if ch.Kustomize == "" {
		if err := p.checkToggles(); err != nil {
			return nil, err
		}
	}
	return p, nil
}

func (p *Plan) projectLayers(in Input, add func(string, map[string]any)) error {
	proj := in.Project.Project
	s := in.Sandbox
	for _, vf := range proj.Spec.ValuesFiles {
		v, err := readValues(filepath.Join(in.Project.Dir, vf))
		if err != nil {
			return err
		}
		add("project file "+vf, v)
	}
	if w := proj.Spec.Always; w != nil {
		v, err := p.wiring("always", *w, in.Data)
		if err != nil {
			return err
		}
		add("always", v)
	}

	for name := range s.Spec.Core {
		if _, ok := proj.Spec.Core[name]; !ok {
			return fmt.Errorf("sandbox sets core.%s, but project %s does not use %s (it uses: %s)",
				name, proj.Name, name, strings.Join(slices.Sorted(maps.Keys(proj.Spec.Core)), ", "))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(proj.Spec.Core)) {
		c := proj.Spec.Core[name]
		mode := s.Spec.Core[name].Mode
		if mode == "" {
			mode = defaultMode(c)
		}
		w := map[v1alpha1.CoreMode]*v1alpha1.Wiring{
			v1alpha1.CoreModeTenant: c.Tenant, v1alpha1.CoreModeMain: c.Main, v1alpha1.CoreModeOwn: c.Own,
		}[mode]
		if w == nil {
			return fmt.Errorf("project %s has no %s wiring for core.%s", proj.Name, mode, name)
		}
		p.Modes[name] = mode
		v, err := p.wiring("core "+name+" "+string(mode), *w, in.Data)
		if err != nil {
			return err
		}
		add("core "+name+" ("+string(mode)+")", v)
	}

	addons, err := expandAddons(proj.Spec.Addons, s.Spec.Addons)
	if err != nil {
		return fmt.Errorf("project %s: %w", proj.Name, err)
	}
	p.Addons = addons
	for _, a := range addons {
		v, err := p.wiring("addon "+a, proj.Spec.Addons[a].Wiring, in.Data)
		if err != nil {
			return err
		}
		add("addon "+a, v)
	}
	return nil
}

// defaultMode is tenant when the Project can wire it, else own.
func defaultMode(c v1alpha1.ProjectCore) v1alpha1.CoreMode {
	if c.Tenant == nil && c.Own != nil {
		return v1alpha1.CoreModeOwn
	}
	return v1alpha1.CoreModeTenant
}

// chartLayers handles a Sandbox that points straight at a chart: add-ons and
// chart.enable are <x>.enabled toggles, and there is no core wiring.
func (p *Plan) chartLayers(in Input, add func(string, map[string]any)) error {
	s := in.Sandbox
	if len(s.Spec.Core) > 0 {
		return fmt.Errorf("sandbox %s sets core but points straight at a chart; core wiring needs a Project", s.Name)
	}
	toggles := slices.Concat(s.Spec.Chart.Enable, s.Spec.Addons)
	slices.Sort(toggles)
	toggles = slices.Compact(toggles)
	p.Addons = slices.Clone(s.Spec.Addons)
	slices.Sort(p.Addons)
	v, err := p.wiring("enable", v1alpha1.Wiring{Enable: toggles}, in.Data)
	if err != nil {
		return err
	}
	add("enable", v)
	return nil
}

// imageLayer points the chart at each image the sandbox builds: through
// values for a chart, through p.Images for a kustomization.
func (p *Plan) imageLayer(in Input, add func(string, map[string]any)) error {
	var defs map[string]v1alpha1.ImageBuild
	if in.Project != nil {
		defs = map[string]v1alpha1.ImageBuild{}
		for _, i := range in.Project.Project.Spec.Images {
			defs[i.Name] = i
		}
	}
	v := map[string]any{}
	kustomize := p.Chart != nil && p.Chart.Kustomize != ""
	for _, b := range in.Sandbox.Spec.Build {
		if defs != nil {
			d, ok := defs[b.Name]
			if !ok {
				return fmt.Errorf("sandbox builds image %q, which project %s does not define", b.Name, in.Project.Project.Name)
			}
			if b.RepositoryKey == "" {
				b.RepositoryKey = d.RepositoryKey
			}
			if b.TagKey == "" {
				b.TagKey = d.TagKey
			}
			if b.Match == "" {
				b.Match = d.Match
			}
		}
		img, ok := in.Data.Images[b.Name]
		if !ok {
			return fmt.Errorf("image %q has not been pushed", b.Name)
		}
		if kustomize {
			p.Images = append(p.Images, ImageRewrite{Name: b.Name, Match: b.Match, Ref: img.Repository + ":" + img.Tag})
			continue
		}
		if b.RepositoryKey == "" {
			return fmt.Errorf("image %q: set repositoryKey so k8scmdr knows which value takes the image", b.Name)
		}
		setPath(v, b.RepositoryKey, img.Repository)
		if b.TagKey != "" {
			setPath(v, b.TagKey, img.Tag)
		}
	}
	add("images", v)
	return nil
}

// wiring turns one Wiring into values: its enable toggles, then its values
// with every string rendered as a template over d.
func (p *Plan) wiring(where string, w v1alpha1.Wiring, d Data) (map[string]any, error) {
	out := map[string]any{}
	for _, e := range w.Enable {
		path := e + ".enabled"
		setPath(out, path, true)
		p.Toggles = append(p.Toggles, path)
	}
	if w.Values != nil && len(w.Values.Raw) > 0 {
		var v map[string]any
		if err := json.Unmarshal(w.Values.Raw, &v); err != nil {
			return nil, fmt.Errorf("%s: values: %w", where, err)
		}
		r, err := renderStrings(v, d)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", where, err)
		}
		out = merge(out, r.(map[string]any))
	}
	for name, data := range w.Secrets {
		if p.Secrets == nil {
			p.Secrets = map[string]map[string]string{}
		}
		if p.Secrets[name] == nil {
			p.Secrets[name] = map[string]string{}
		}
		for k, v := range data {
			r, err := renderString(v, d)
			if err != nil {
				return nil, fmt.Errorf("%s: secrets: %s: %s: %w", where, name, k, err)
			}
			p.Secrets[name][k] = r
		}
	}
	p.Drop = append(p.Drop, w.Drop...)
	return out, nil
}

// renderStrings walks v and renders each string containing {{ as a
// template. Rendering strings one at a time, rather than the YAML as a whole,
// means a password can never break the document's structure.
func renderStrings(v any, d Data) (any, error) {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			r, err := renderStrings(x, d)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", k, err)
			}
			out[k] = r
		}
		return out, nil
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			r, err := renderStrings(x, d)
			if err != nil {
				return nil, fmt.Errorf("[%d]: %w", i, err)
			}
			out[i] = r
		}
		return out, nil
	case string:
		return renderString(t, d)
	default:
		return v, nil
	}
}

func renderString(s string, d Data) (string, error) {
	if !strings.Contains(s, "{{") {
		return s, nil
	}
	random := d.Random
	if random == nil {
		random = NewRandoms(nil)
	}
	tpl, err := template.New("value").Option("missingkey=error").
		Funcs(template.FuncMap{"random": random.Get}).Parse(s)
	if err != nil {
		return "", err
	}
	var b bytes.Buffer
	if err := tpl.Execute(&b, d); err != nil {
		return "", err
	}
	return b.String(), nil
}

// expandAddons adds every add-on's requires, and fails on unknown names.
func expandAddons(catalogue map[string]v1alpha1.Addon, want []string) ([]string, error) {
	seen := map[string]bool{}
	var visit func(name, from string) error
	visit = func(name, from string) error {
		if seen[name] {
			return nil
		}
		a, ok := catalogue[name]
		if !ok {
			msg := fmt.Sprintf("unknown add-on %q", name)
			if from != "" {
				msg += fmt.Sprintf(" (required by %s)", from)
			}
			return fmt.Errorf("%s; add-ons: %s", msg, strings.Join(slices.Sorted(maps.Keys(catalogue)), ", "))
		}
		seen[name] = true
		for _, r := range a.Requires {
			if err := visit(r, name); err != nil {
				return err
			}
		}
		return nil
	}
	for _, w := range want {
		if err := visit(w, ""); err != nil {
			return nil, err
		}
	}
	return slices.Sorted(maps.Keys(seen)), nil
}

// checkToggles makes sure every <x>.enabled the plan sets already exists in
// the chart as a boolean, so a typo or a renamed component fails loudly
// instead of being ignored by the chart.
func (p *Plan) checkToggles() error {
	defaults, err := util.CoalesceValues(p.Chart.Chart, map[string]any{})
	if err != nil {
		return err
	}
	var bad []string
	for _, t := range p.Toggles {
		v, ok := getPath(defaults, t)
		if _, isBool := v.(bool); !ok || !isBool {
			bad = append(bad, t)
		}
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		return fmt.Errorf("the chart has no boolean %s", strings.Join(slices.Compact(bad), ", "))
	}
	return nil
}

func readValues(path string) (map[string]any, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	v := map[string]any{}
	if err := yaml.Unmarshal(b, &v); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return v, nil
}

// merge returns dst with src merged on top: maps merge key by key, anything
// else in src replaces dst. dst is not modified.
func merge(dst, src map[string]any) map[string]any {
	out := maps.Clone(dst)
	if out == nil {
		out = map[string]any{}
	}
	for k, v := range src {
		if sm, ok := v.(map[string]any); ok {
			if dm, ok := out[k].(map[string]any); ok {
				out[k] = merge(dm, sm)
				continue
			}
		}
		out[k] = v
	}
	return out
}

func setPath(m map[string]any, path string, v any) {
	parts := strings.Split(path, ".")
	for _, p := range parts[:len(parts)-1] {
		next, ok := m[p].(map[string]any)
		if !ok {
			next = map[string]any{}
			m[p] = next
		}
		m = next
	}
	m[parts[len(parts)-1]] = v
}

func getPath(m map[string]any, path string) (any, bool) {
	var cur any = m
	for _, p := range strings.Split(path, ".") {
		mm, ok := asMap(cur)
		if !ok {
			return nil, false
		}
		cur, ok = mm[p]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

func asMap(v any) (map[string]any, bool) {
	switch t := v.(type) {
	case map[string]any:
		return t, true
	default:
		// Helm's common.Values is a named map type.
		if m, ok := v.(interface{ AsMap() map[string]any }); ok {
			return m.AsMap(), true
		}
		return nil, false
	}
}

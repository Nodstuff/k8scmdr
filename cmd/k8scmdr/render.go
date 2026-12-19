package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	"sigs.k8s.io/yaml"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/config"
	"github.com/Nodstuff/k8scmdr/internal/core"
	"github.com/Nodstuff/k8scmdr/internal/kube"
	"github.com/Nodstuff/k8scmdr/internal/project"
	"github.com/Nodstuff/k8scmdr/internal/spec"
)

type renderOpts struct {
	file       string
	project    string
	catalogues []string
	name       string
	cluster    string
	addons     []string
	allAddons  bool
	core       []string
	output     string
	source     string
	verbose    bool
}

func newRender() *cobra.Command {
	var o renderOpts
	cmd := &cobra.Command{
		Use:   "render (-f SANDBOX | --project NAME)",
		Short: "Render a sandbox's chart offline and check it can run in a namespace",
		Long: "Fetches the chart, layers the values exactly as `up` will (with placeholder\n" +
			"tenants), renders it like `helm template` and lists anything that cannot run\n" +
			"in a sandbox namespace: cluster-scoped kinds, CRDs, objects aimed at other\n" +
			"namespaces and, with --cluster, kinds the cluster does not serve. Exits 1 when\n" +
			"there are problems. Use it to check a Project before deploying it.",
		Example: "  k8scmdr render --project myapp --all-addons          # summary and check\n" +
			"  k8scmdr render --project myapp -o manifest           # the YAML\n" +
			"  k8scmdr render --project myapp --source ~/src/myapp  # your checkout's chart\n" +
			"  k8scmdr render -f sandbox.yaml -c dev                # check kinds against a cluster",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runRender(cmd.Context(), cmd.OutOrStdout(), cmd.ErrOrStderr(), o)
		},
	}
	f := cmd.Flags()
	f.StringVarP(&o.file, "file", "f", "", "Sandbox file")
	f.StringVar(&o.project, "project", "", "render a Project from a catalogue instead of a Sandbox file")
	f.StringArrayVar(&o.catalogues, "catalogue", nil, "catalogue directory or git URL (repeatable; replaces the config's catalogues)")
	f.StringVar(&o.name, "name", "render", "sandbox name, with --project")
	f.StringVarP(&o.cluster, "cluster", "c", "", "take the domain from this cluster and check kinds against it")
	f.StringArrayVar(&o.addons, "addon", nil, "add-on to turn on, with --project (repeatable)")
	f.BoolVar(&o.allAddons, "all-addons", false, "turn on every add-on, with --project")
	f.StringArrayVar(&o.core, "core", nil, "core mode, such as postgres=own, with --project (repeatable)")
	f.StringVarP(&o.output, "output", "o", "summary", "summary, manifest or values")
	f.StringVar(&o.source, "source", "", "use this local checkout instead of the Project's chart source, with --project")
	f.BoolVarP(&o.verbose, "verbose", "v", false, "show fetch progress")
	return cmd
}

func newProject() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "project",
		Short: "List the Projects in your catalogues",
		Long: "A Project is a saved recipe for one app: its chart, values, images and\n" +
			"add-ons. Projects live in catalogues, the directories and git repos listed\n" +
			"under `catalogues:` in ~/.config/k8scmdr/config.yaml.",
	}
	var cats []string
	ls := &cobra.Command{
		Use:   "ls",
		Short: "List Projects, their add-ons and core services",
		Long: "Lists every Project in your catalogues (or in those given with --catalogue):\n" +
			"the shared services it can use, its add-ons and which catalogue it is in.\n" +
			"Git catalogues are fetched first.",
		Example: "  k8scmdr project ls\n" +
			"  k8scmdr project ls --catalogue https://github.com/org/k8scmdr-catalogue#main",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f, refs, err := fetcher(cats, cmd.ErrOrStderr(), false)
			if err != nil {
				return err
			}
			list, err := f.OpenCatalogues(cmd.Context(), refs)
			if err != nil {
				return err
			}
			w := newTable(cmd.OutOrStdout())
			fmt.Fprintln(w, "NAME\tCORE\tADD-ONS\tCATALOGUE")
			for _, c := range list {
				entries, err := c.List()
				if err != nil {
					return err
				}
				for _, e := range entries {
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", e.Project.Name,
						orDash(strings.Join(slices.Sorted(maps.Keys(e.Project.Spec.Core)), ",")),
						orDash(strings.Join(slices.Sorted(maps.Keys(e.Project.Spec.Addons)), ",")), c.Ref)
				}
			}
			return w.Flush()
		},
	}
	ls.Flags().StringArrayVar(&cats, "catalogue", nil, "catalogue directory or git URL (repeatable)")
	cmd.AddCommand(ls)
	return cmd
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// fetcher returns a Fetcher on k8scmdr's cache and the catalogues to use:
// the flag's if given, else the config's.
func fetcher(flagCats []string, log io.Writer, verbose bool) (*project.Fetcher, []string, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, nil, err
	}
	cache, err := config.CacheDir()
	if err != nil {
		return nil, nil, err
	}
	f := &project.Fetcher{CacheDir: filepath.Join(cache, "sources")}
	if verbose {
		f.Log = log
	}
	cats := flagCats
	if len(cats) == 0 {
		cats = cfg.Catalogues
	}
	return f, cats, nil
}

func runRender(ctx context.Context, stdout, stderr io.Writer, o renderOpts) error {
	if (o.file == "") == (o.project == "") {
		return errors.New("give exactly one of -f and --project")
	}
	f, refs, err := fetcher(o.catalogues, stderr, o.verbose)
	if err != nil {
		return err
	}
	in := project.Input{}
	if o.file != "" {
		if err := projectOnlyFlags(o); err != nil {
			return err
		}
		s, err := readSandbox(o.file)
		if err != nil {
			return err
		}
		in.Sandbox = s
		in.SandboxDir = filepath.Dir(o.file)
		if s.Spec.Target.Cluster != "" && o.cluster == "" {
			o.cluster = s.Spec.Target.Cluster
		}
	}
	projectName := o.project
	if in.Sandbox != nil {
		projectName = in.Sandbox.Spec.Project
	}
	if projectName != "" {
		cats, err := f.OpenCatalogues(ctx, refs)
		if err != nil {
			return err
		}
		e, err := project.Find(cats, projectName)
		if err != nil {
			return err
		}
		in.Project = &e
	}
	if in.Sandbox == nil {
		s, err := sandboxFor(o, in.Project)
		if err != nil {
			return err
		}
		if o.source == "" {
			s.Spec.Build = nil
		}
		in.Sandbox = s
	}

	clusterName, domain := "render", "render.sbx.k8scmdr.invalid"
	var scope project.Scope
	if o.cluster != "" {
		var err error
		if domain, scope, err = clusterContext(ctx, o.cluster); err != nil {
			if o.file == "" {
				return err
			}
			// A Sandbox file's target may not exist yet; render offline.
			fmt.Fprintf(stderr, "note: rendering offline: %v\n", err)
			domain, scope = o.cluster+".sbx.k8scmdr.invalid", nil
		}
		clusterName = o.cluster
	}
	d := project.NewData(in.Sandbox.Name, in.Sandbox.Spec.Owner, clusterName, domain)
	if in.Data, err = project.Placeholders(d, in.Project, in.Sandbox); err != nil {
		return err
	}

	plan, err := project.Prepare(ctx, f, in)
	if err != nil {
		return err
	}
	if o.output == "values" {
		b, err := yaml.Marshal(plan.Values)
		if err != nil {
			return err
		}
		_, err = stdout.Write(b)
		return err
	}
	r, err := project.Render(ctx, plan)
	if err != nil {
		return err
	}
	problems := project.Check(r, plan.Namespace, scope)
	switch o.output {
	case "manifest":
		fmt.Fprint(stdout, r.Manifest)
	case "summary":
		printPlan(stdout, plan, r, in)
	default:
		return fmt.Errorf("unknown output %q: use summary, manifest or values", o.output)
	}
	if len(problems) > 0 {
		fmt.Fprintf(stderr, "✗ %d problem(s) stop this running as a namespace sandbox:\n", len(problems))
		for _, p := range problems {
			fmt.Fprintf(stderr, "  - %s\n", p)
		}
		return errors.New("render check failed")
	}
	if o.output == "summary" {
		if len(r.ClusterObjects(scope)) > 0 {
			fmt.Fprintln(stdout, "✓ runs in a namespace, plus the cluster-scoped objects the Project allows; no CRDs or other namespaces")
		} else {
			fmt.Fprintln(stdout, "✓ runs in a namespace: no cluster-scoped kinds, CRDs or other namespaces")
		}
	}
	return nil
}

// projectOnlyFlags refuses the flags that describe a sandbox with
// --project, which a Sandbox file would silently override.
func projectOnlyFlags(o renderOpts) error {
	if len(o.addons) > 0 || o.allAddons || len(o.core) > 0 || o.source != "" {
		return errors.New("--addon, --all-addons, --core and --source go with --project; a Sandbox file says these itself")
	}
	return nil
}

func readSandbox(path string) (*v1alpha1.Sandbox, error) {
	fh, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	docs, err := spec.Parse(fh)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for _, d := range docs {
		if s, ok := d.Object.(*v1alpha1.Sandbox); ok {
			return s, nil
		}
	}
	return nil, fmt.Errorf("%s: no Sandbox in the file", path)
}

// sandboxFor builds the Sandbox that --project and its flags describe. It
// builds every image that is not owned by an add-on left off; callers drop
// the builds when there is no --source, so the chart's own images run.
func sandboxFor(o renderOpts, e *project.Entry) (*v1alpha1.Sandbox, error) {
	p := e.Project
	s := &v1alpha1.Sandbox{
		ObjectMeta: metav1.ObjectMeta{Name: o.name},
		Spec: v1alpha1.SandboxSpec{
			Project: p.Name,
			Target:  v1alpha1.SandboxTarget{Cluster: "render"},
			Addons:  o.addons,
			Core:    map[string]v1alpha1.CoreBinding{},
		},
	}
	if err := core.ValidateName(o.name); err != nil {
		return nil, err
	}
	if o.source != "" {
		s.Spec.Source = &v1alpha1.ChartSource{Path: o.source}
	}
	if o.allAddons {
		s.Spec.Addons = slices.Sorted(maps.Keys(p.Spec.Addons))
	}
	for _, c := range o.core {
		k, v, ok := strings.Cut(c, "=")
		if !ok {
			return nil, fmt.Errorf("--core %q: want service=mode", c)
		}
		s.Spec.Core[k] = v1alpha1.CoreBinding{Mode: v1alpha1.CoreMode(v)}
	}
	on := map[string]bool{}
	for _, a := range s.Spec.Addons {
		on[a] = true
	}
	owned := map[string]string{}
	for name, a := range p.Spec.Addons {
		for _, i := range a.Images {
			owned[i] = name
		}
	}
	for _, i := range p.Spec.Images {
		if a, ok := owned[i.Name]; ok && !on[a] {
			continue
		}
		s.Spec.Build = append(s.Spec.Build, v1alpha1.ImageBuild{Name: i.Name})
	}
	return s, nil
}

// clusterContext returns a cluster's sandbox domain and a scope backed by
// its discovery API.
func clusterContext(ctx context.Context, name string) (string, project.Scope, error) {
	m, err := newManager(ctx, io.Discard)
	if err != nil {
		return "", nil, err
	}
	c, err := m.Store.Get(ctx, name)
	if err != nil {
		return "", nil, fmt.Errorf("cluster %s: %w", name, err)
	}
	kc, err := kubeconfigPath(name)
	if err != nil {
		return "", nil, err
	}
	cfg, err := kube.RESTConfig(kc)
	if err != nil {
		return "", nil, err
	}
	scope, err := discoveryScope(cfg)
	if err != nil {
		return "", nil, fmt.Errorf("discovering %s's API: %w", name, err)
	}
	return name + "." + c.Spec.DNS.Zone, scope, nil
}

func printPlan(w io.Writer, p *project.Plan, r *project.Rendered, in project.Input) {
	t := newTable(w)
	src := p.Chart.Describe()
	if p.Chart.Revision != "" {
		src += " @ " + p.Chart.Revision
	}
	if in.Project != nil {
		fmt.Fprintf(t, "project\t%s (%s)\n", in.Project.Project.Name, in.Project.Dir)
	}
	if p.Chart.Kustomize != "" {
		fmt.Fprintf(t, "kustomize\t%s\n", src)
	} else {
		fmt.Fprintf(t, "chart\t%s\n", src)
	}
	fmt.Fprintf(t, "release\t%s in %s\n", p.Release, p.Namespace)
	if len(p.Modes) > 0 {
		var modes []string
		for _, k := range slices.Sorted(maps.Keys(p.Modes)) {
			modes = append(modes, k+"="+string(p.Modes[k]))
		}
		fmt.Fprintf(t, "core\t%s\n", strings.Join(modes, " "))
	}
	fmt.Fprintf(t, "add-ons\t%s\n", orDash(strings.Join(p.Addons, ", ")))
	var layers []string
	for _, l := range p.Layers {
		layers = append(layers, l.Name)
	}
	fmt.Fprintf(t, "layers\t%s\n", orDash(strings.Join(layers, " → ")))
	var kinds []string
	for _, k := range r.Kinds() {
		kinds = append(kinds, fmt.Sprintf("%s %d", k.Kind, k.Count))
	}
	fmt.Fprintf(t, "objects\t%d: %s\n", len(r.Objects), strings.Join(kinds, ", "))
	if len(r.Dropped) > 0 {
		var d []string
		for _, o := range r.Dropped {
			d = append(d, o.Kind+"/"+o.Name)
		}
		fmt.Fprintf(t, "dropped\t%s\n", strings.Join(d, ", "))
	}
	if len(p.Secrets) > 0 {
		fmt.Fprintf(t, "secrets\t%s\n", strings.Join(slices.Sorted(maps.Keys(p.Secrets)), ", "))
	}
	if objs := r.ClusterObjects(nil); len(objs) > 0 {
		var c []string
		for _, o := range objs {
			c = append(c, o.Kind+"/"+o.Name)
		}
		fmt.Fprintf(t, "cluster-scoped\t%s (allowed by the Project; labelled for the sandbox, removed with it)\n", strings.Join(c, ", "))
	}
	t.Flush()
}

func newTable(w io.Writer) *tabwriter.Writer { return tabwriter.NewWriter(w, 0, 0, 2, ' ', 0) }

// discoveryScope answers which kinds a cluster namespaces, from its API.
func discoveryScope(cfg *rest.Config) (project.Scope, error) {
	dc, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return nil, err
	}
	groups, err := restmapper.GetAPIGroupResources(dc)
	if err != nil {
		return nil, err
	}
	mapper := restmapper.NewDiscoveryRESTMapper(groups)
	return func(apiVersion, kind string) (bool, bool) {
		gv, err := schema.ParseGroupVersion(apiVersion)
		if err != nil {
			return false, false
		}
		mp, err := mapper.RESTMapping(gv.WithKind(kind).GroupKind(), gv.Version)
		if err != nil {
			return false, false
		}
		return mp.Scope.Name() == "namespace", true
	}, nil
}

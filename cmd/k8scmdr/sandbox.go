package main

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/config"
	"github.com/Nodstuff/k8scmdr/internal/core"
	"github.com/Nodstuff/k8scmdr/internal/platform"
	"github.com/Nodstuff/k8scmdr/internal/project"
	"github.com/Nodstuff/k8scmdr/internal/sandbox"
)

// sandboxEnv connects to a cluster for sandbox work.
func sandboxEnv(ctx context.Context, clusterName string, log io.Writer, cats []string, verbose bool) (*sandbox.Env, func(), error) {
	name, err := pickCluster(clusterName)
	if err != nil {
		return nil, nil, err
	}
	ce, err := coreEnv(ctx, name, log)
	if err != nil {
		return nil, nil, err
	}
	f, _, err := fetcher(cats, log, verbose)
	if err != nil {
		ce.Close()
		return nil, nil, err
	}
	scope, err := discoveryScope(ce.Config)
	if err != nil {
		ce.Close()
		return nil, nil, fmt.Errorf("discovering %s's API: %w", name, err)
	}
	return &sandbox.Env{Core: ce, Fetcher: f, Log: log, Scope: scope}, ce.Close, nil
}

// pickCluster returns name, or the only cluster this machine has a
// kubeconfig for.
func pickCluster(name string) (string, error) {
	if name != "" {
		return name, nil
	}
	names := clusterNames()
	if len(names) == 1 {
		return names[0], nil
	}
	if len(names) == 0 {
		return "", errors.New("no clusters on this machine: join one with `k8scmdr vpn join NAME --config FILE` (from an admin's `vpn invite`), or `k8scmdr cluster kubeconfig NAME` while its public endpoint is open; or make your own with `k8scmdr cluster up -f FILE`")
	}
	return "", fmt.Errorf("give -c CLUSTER (one of %s)", strings.Join(names, ", "))
}

// openProject finds a Project in the catalogues.
func openProject(ctx context.Context, e *sandbox.Env, cats []string, name string) (*project.Entry, error) {
	if name == "" {
		return nil, nil
	}
	_, refs, err := fetcher(cats, io.Discard, false)
	if err != nil {
		return nil, err
	}
	list, err := e.Fetcher.OpenCatalogues(ctx, refs)
	if err != nil {
		return nil, err
	}
	en, err := project.Find(list, name)
	if err != nil {
		return nil, err
	}
	return &en, nil
}

type upOpts struct {
	renderOpts
	noBuild bool
	builder string
	ttl     time.Duration
	// gateway is installed if the cluster has none and the Project names
	// none.
	gateway string
}

func newUp() *cobra.Command {
	var o upOpts
	cmd := &cobra.Command{
		Use:   "up (-f SANDBOX | --project NAME) [-c CLUSTER]",
		Short: "Create or update a sandbox and print its URLs",
		Long: "Creates the sandbox's namespace and its tenant on the cluster's core, builds\n" +
			"its images from your checkout and pushes them to the cluster's registry, then\n" +
			"installs the chart and waits until it is ready. With --project and no\n" +
			"--source, nothing is built and the chart's own images run. Running it again\n" +
			"deploys again with the same passwords and tenant.",
		Example: "  k8scmdr up --project myapp --source ~/src/myapp --addon ui\n" +
			"  k8scmdr up -f sandbox.yaml",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runUp(cmd.Context(), cmd.OutOrStdout(), cmd.ErrOrStderr(), o)
		},
	}
	f := cmd.Flags()
	f.StringVarP(&o.file, "file", "f", "", "Sandbox file")
	f.StringVar(&o.project, "project", "", "Project from a catalogue")
	f.StringArrayVar(&o.catalogues, "catalogue", nil, "catalogue directory or git URL (repeatable; replaces the config's)")
	f.StringVar(&o.name, "name", "", "sandbox name, with --project (default <user>-<project>)")
	f.StringVarP(&o.cluster, "cluster", "c", "", "cluster (default: the Sandbox's target, or your only cluster)")
	f.StringArrayVar(&o.addons, "addon", nil, "add-on to turn on, with --project (repeatable)")
	f.BoolVar(&o.allAddons, "all-addons", false, "turn on every add-on, with --project")
	f.StringArrayVar(&o.core, "core", nil, "core mode such as postgres=own, with --project (repeatable)")
	f.StringVar(&o.source, "source", "", "local checkout to build images and take the chart from, with --project")
	f.BoolVar(&o.noBuild, "no-build", false, "reuse the images the last deploy pushed")
	f.DurationVar(&o.ttl, "ttl", 0, "delete the sandbox this long after this deploy (default: the Sandbox's ttl, or 24h)")
	f.StringVar(&o.gateway, "gateway", "", "on a cluster with no gateway yet: install portus or envoy (default: the Project's, else portus)")
	f.StringVar(&o.builder, "builder", "", "Dockerfile builder: docker or container (default: whichever is running)")
	f.BoolVarP(&o.verbose, "verbose", "v", false, "show fetch progress")
	return cmd
}

func runUp(ctx context.Context, stdout, stderr io.Writer, o upOpts) error {
	if (o.file == "") == (o.project == "") {
		return errors.New("give exactly one of -f and --project")
	}
	var s *v1alpha1.Sandbox
	dir := ""
	if o.file != "" {
		if err := projectOnlyFlags(o.renderOpts); err != nil {
			return err
		}
		if o.name != "" {
			return errors.New("--name goes with --project; a Sandbox file names the sandbox in metadata.name")
		}
		var err error
		if s, err = readSandbox(o.file); err != nil {
			return err
		}
		dir = filepath.Dir(o.file)
		if o.cluster == "" {
			o.cluster = s.Spec.Target.Cluster
		}
	}
	e, done, err := sandboxEnv(ctx, o.cluster, stderr, o.catalogues, o.verbose)
	if err != nil {
		return err
	}
	defer done()
	start := time.Now()
	s, res, err := upWith(ctx, e, o, s, dir)
	if err != nil {
		return err
	}
	if src := s.Spec.Source; src != nil && src.Path != "" {
		rememberSource(s.Spec.Project, src.Path)
	}
	printResult(stdout, s.Name, res, time.Since(start))
	return nil
}

// upWith creates or updates a sandbox from o on e's cluster: s and dir when
// it came from a file, else built from o's Project and flags.
func upWith(ctx context.Context, e *sandbox.Env, o upOpts, s *v1alpha1.Sandbox, dir string) (*v1alpha1.Sandbox, *sandbox.Result, error) {
	projectName := o.project
	if s != nil {
		projectName = s.Spec.Project
	}
	proj, err := openProject(ctx, e, o.catalogues, projectName)
	if err != nil {
		return nil, nil, err
	}
	if s == nil {
		if o.name == "" {
			me, err := sandbox.Me(ctx, e)
			if err != nil {
				return nil, nil, err
			}
			if o.name, err = defaultNameOn(ctx, e, me, currentUser(), o.project); err != nil {
				return nil, nil, err
			}
		}
		if o.source != "" {
			abs, err := filepath.Abs(expandTilde(o.source))
			if err != nil {
				return nil, nil, err
			}
			o.source = abs
		}
		if s, err = sandboxFor(o.renderOpts, proj); err != nil {
			return nil, nil, err
		}
		if o.source == "" && !o.noBuild {
			s.Spec.Build = nil
		}
		s.APIVersion, s.Kind = v1alpha1.GroupVersion.String(), "Sandbox"
	}
	s.Spec.Target.Cluster = e.Core.Cluster.Name
	if o.ttl > 0 {
		s.Spec.TTL = &metav1.Duration{Duration: o.ttl}
	}
	if o.noBuild {
		// fine: Deploy reuses the record's images
	} else if s.Spec.Source == nil && s.Spec.Chart == nil && len(s.Spec.Build) > 0 {
		return nil, nil, fmt.Errorf("%s builds %s from your checkout: give --source DIR, or --no-build to reuse the last images", s.Name, buildNames(s))
	}
	if err := ensureGateway(ctx, e, proj, o.gateway); err != nil {
		return nil, nil, err
	}
	res, err := sandbox.Deploy(ctx, e, sandbox.Options{Sandbox: s, SandboxDir: dir, Project: proj, NoBuild: o.noBuild, Builder: o.builder})
	if err != nil {
		return nil, nil, err
	}
	return s, res, nil
}

func buildNames(s *v1alpha1.Sandbox) string {
	var n []string
	for _, b := range s.Spec.Build {
		n = append(n, b.Name)
	}
	return strings.Join(n, ", ")
}

func printResult(w io.Writer, name string, res *sandbox.Result, took time.Duration) {
	fmt.Fprintf(w, "\n✓ sandbox %s is up in %s (%s)\n", name, res.Namespace, took.Round(time.Second))
	for _, u := range res.URLs {
		fmt.Fprintf(w, "  %s\n", u)
	}
	if len(res.Login) == 2 {
		fmt.Fprintf(w, "  log in through Dex as %s, password %s\n", res.Login[0], res.Login[1])
	}
	if !res.ExpiresAt.IsZero() {
		fmt.Fprintf(w, "  deleted in %s, at %s, unless you deploy again or run `k8scmdr extend %s`\n",
			until(res.ExpiresAt), res.ExpiresAt.Local().Format("Mon 15:04"), name)
	}
}

// ago says how long ago t was, to the minute.
func ago(t time.Time) string {
	d := time.Since(t).Round(time.Minute)
	if d <= 0 {
		return "just now"
	}
	return strings.TrimSuffix(d.String(), "0s") + " ago"
}

// expiry says when a sandbox expiring at t goes: "in 3h0m", or "overdue
// 12m" once that has passed.
func expiry(t time.Time) string {
	if d := time.Since(t).Round(time.Minute); d > 0 {
		return "overdue " + strings.TrimSuffix(d.String(), "0s")
	}
	return "in " + until(t)
}

// reaperLate is how far past its expiry a sandbox must be before `ls` and
// `status` say the reaper may be broken. The reaper sweeps every 30s, but
// each teardown may take up to 10 minutes and it takes them one at a time.
const reaperLate = 30 * time.Minute

// overdueHint warns of sandboxes the reaper should have deleted by now.
func overdueHint(cluster string, names []string) string {
	return fmt.Sprintf("warning: more than %s past expiry on %s: %s. The cluster's reaper may be down or failing to delete them; `kubectl -n %s logs deploy/k8scmdr-reaper` says which",
		strings.TrimSuffix(reaperLate.String(), "0s"), cluster, strings.Join(names, ", "), platform.Namespace)
}

// until says how long until t, to the minute.
func until(t time.Time) string {
	d := time.Until(t).Round(time.Minute)
	if d <= 0 {
		return "now"
	}
	return strings.TrimSuffix(d.String(), "0s")
}

func expandTilde(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, rest)
		}
	}
	return p
}

// defaultSandboxName is <user>-<project>. When that is too long for a
// sandbox name the user part is cut, not the project's, so two Projects
// never share a default name; a Project name too long on its own is cut and
// ends in a hash of the whole name.
func defaultSandboxName(user, proj string) string {
	u := strings.Trim(nonLabel.ReplaceAllString(strings.ToLower(user), "-"), "-")
	if u == "" {
		u = "me"
	}
	n := u + "-" + proj
	if len(n) > 20 {
		if keep := 20 - len(proj) - 1; keep >= 1 {
			n = strings.TrimRight(u[:min(keep, len(u))], "-") + "-" + proj
		} else {
			h := fnv.New32a()
			h.Write([]byte(n))
			n = strings.TrimRight(proj[:14], "-") + fmt.Sprintf("-%05x", h.Sum32()&0xfffff)
		}
	}
	if core.ValidateName(n) != nil {
		return proj
	}
	return n
}

// defaultNameOn is the name `up` gives a sandbox without --name. Default
// names once came from the OS user name cut at 20 characters; a sandbox of
// yours for the same Project still under that name is the one updated, so
// upgrading k8scmdr does not leave it running beside a new one.
func defaultNameOn(ctx context.Context, e *sandbox.Env, me, osUser, proj string) (string, error) {
	n := defaultSandboxName(me, proj)
	old := oldDefaultSandboxName(osUser, proj)
	if _, err := sandbox.Get(ctx, e, n); !apierrors.IsNotFound(err) {
		return n, err
	}
	r, err := sandbox.Get(ctx, e, old)
	if apierrors.IsNotFound(err) {
		return n, nil
	}
	if err != nil {
		return "", fmt.Errorf("checking for your sandbox %s from an older k8scmdr: %w; give --name to skip the check", old, err)
	}
	if r.Sandbox.Spec.Project != proj || r.Sandbox.Spec.Owner != me {
		return n, nil
	}
	fmt.Fprintf(e.Log, "→ updating your sandbox %s, named as older k8scmdr versions did; --name %s starts one under the new default name\n", old, n)
	return old, nil
}

// oldDefaultSandboxName is the default name before it came from the
// cluster's name for you.
func oldDefaultSandboxName(osUser, proj string) string {
	if osUser == "" {
		osUser = "me"
	}
	n := strings.Trim(nonLabel.ReplaceAllString(strings.ToLower(osUser), "-")+"-"+proj, "-")
	if len(n) > 20 {
		n = strings.TrimRight(n[:20], "-")
	}
	if core.ValidateName(n) != nil {
		return proj
	}
	return n
}

func newDeploy() *cobra.Command {
	var (
		clusterName, builder string
		cats, only           []string
		noBuild              bool
	)
	cmd := &cobra.Command{
		Use:   "deploy NAME",
		Short: "Rebuild a sandbox's images and deploy it again, as it was last brought up",
		Long: "Deploys an existing sandbox again with the settings it was last brought up\n" +
			"with: the same Project, checkout, add-ons and shared-service modes. Images\n" +
			"are rebuilt from the checkout and pushed; passwords and the tenant are kept.\n" +
			"Use it after changing your code. The sandbox's lifetime starts again.",
		Example: "  k8scmdr deploy alice-myapp\n" +
			"  k8scmdr deploy alice-myapp --only api   # rebuild one image, reuse the rest\n" +
			"  k8scmdr deploy alice-myapp --no-build   # just reinstall the chart",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			e, done, err := sandboxEnv(ctx, clusterName, cmd.ErrOrStderr(), cats, false)
			if err != nil {
				return err
			}
			defer done()
			start := time.Now()
			res, err := redeploy(ctx, e, args[0], cats, sandbox.Options{NoBuild: noBuild, Only: only, Builder: builder})
			if err != nil {
				return err
			}
			printResult(cmd.OutOrStdout(), args[0], res, time.Since(start))
			return nil
		},
	}
	cmd.Flags().StringVarP(&clusterName, "cluster", "c", "", "cluster (default: your only cluster)")
	cmd.Flags().StringArrayVar(&cats, "catalogue", nil, "catalogue directory or git URL (repeatable)")
	cmd.Flags().BoolVar(&noBuild, "no-build", false, "reuse the images the last deploy pushed")
	cmd.Flags().StringSliceVar(&only, "only", nil, "rebuild only these images and reuse the rest")
	cmd.Flags().StringVar(&builder, "builder", "", "Dockerfile builder: docker or container")
	return cmd
}

func newDown() *cobra.Command {
	var clusterName string
	cmd := &cobra.Command{
		Use:   "down NAME",
		Short: "Delete a sandbox: its release, owned namespaces, namespace, volumes and tenant",
		Long: "Deletes a sandbox now, rather than waiting for its lifetime to run out: its\n" +
			"routes, its Helm release (with hooks), its images in the registry, the\n" +
			"namespaces it owns, its tenant on the shared services, then its namespace\n" +
			"and volumes. Only the sandbox's owner or a cluster admin may delete it.",
		Example: "  k8scmdr down alice-myapp",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			e, done, err := sandboxEnv(ctx, clusterName, cmd.ErrOrStderr(), nil, false)
			if err != nil {
				return err
			}
			defer done()
			if err := sandbox.Down(ctx, e, args[0]); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "✓ sandbox %s is gone\n", args[0])
			return nil
		},
	}
	cmd.Flags().StringVarP(&clusterName, "cluster", "c", "", "cluster (default: your only cluster)")
	return cmd
}

func newLs() *cobra.Command {
	var clusterName string
	cmd := &cobra.Command{
		Use:   "ls",
		Short: "List the sandboxes on every cluster",
		Long: "Lists the sandboxes on every cluster in the state bucket that this machine\n" +
			"has a kubeconfig for, or on one with -c, and notes on stderr the clusters\n" +
			"it leaves out or that are not Ready. EXPIRES is when the cluster's reaper\n" +
			"deletes the sandbox; deploying again or `k8scmdr extend` moves it. A\n" +
			"sandbox well overdue gets a warning: the reaper is down or failing.\n" +
			"PROBLEM is the first thing stopping it from being ready. You see your own\n" +
			"sandboxes; cluster admins see everyone's.",
		Example: "  k8scmdr ls\n" +
			"  k8scmdr ls -c dev",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			names := []string{clusterName}
			if clusterName == "" {
				names = lsClusters(ctx, cmd.ErrOrStderr())
			}
			t := newTable(cmd.OutOrStdout())
			fmt.Fprintln(t, "CLUSTER\tNAME\tPROJECT\tOWNER\tPHASE\tPODS\tDEPLOYED\tEXPIRES\tPROBLEM")
			var failed, notes []string
			for _, name := range names {
				rows, err := listOn(ctx, name)
				if err != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "%s: %v\n", name, err)
					failed = append(failed, name)
					continue
				}
				var late []string
				for _, r := range rows {
					dep, exp := "-", "never"
					if !r.DeployedAt.IsZero() {
						dep = ago(r.DeployedAt)
					}
					if !r.ExpiresAt.IsZero() {
						exp = expiry(r.ExpiresAt)
						if time.Since(r.ExpiresAt) > reaperLate {
							late = append(late, r.Name)
						}
					}
					fmt.Fprintf(t, "%s\t%s\t%s\t%s\t%s\t%d/%d\t%s\t%s\t%s\n", name, r.Name, orDash(r.Project), orDash(r.Owner), r.Phase(), r.Ready, r.Total, dep, exp, orDash(r.Problem))
				}
				if len(late) > 0 {
					notes = append(notes, overdueHint(name, late))
				}
			}
			if err := t.Flush(); err != nil {
				return err
			}
			for _, n := range notes {
				fmt.Fprintln(cmd.ErrOrStderr(), n)
			}
			if len(failed) > 0 {
				return fmt.Errorf("could not list %s", strings.Join(failed, ", "))
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&clusterName, "cluster", "c", "", "only this cluster")
	return cmd
}

// lsClusters names the clusters `ls` lists: every one this machine has a
// kubeconfig for and the state bucket has a record of. The others, and those
// whose record is not Ready, are noted on log; `ls` does not fail for them.
func lsClusters(ctx context.Context, log io.Writer) []string {
	names := clusterNames()
	m, err := newManager(ctx, io.Discard)
	if err == nil {
		var cs []*v1alpha1.Cluster
		cs, err = m.List(ctx)
		if unreadable(err) {
			fmt.Fprintln(log, "warning:", err)
			err = nil
		}
		if err == nil {
			var notes []string
			names, notes = lsNotes(cs, names)
			for _, n := range notes {
				fmt.Fprintf(log, "note: %s\n", n)
			}
		}
	}
	if err != nil {
		fmt.Fprintf(log, "note: could not read the cluster records, so only clusters with a kubeconfig here are listed: %v\n", err)
	}
	return names
}

// lsNotes picks the joined clusters that have a record, and says which it
// leaves out (no kubeconfig here, or no record) and which it lists although
// they are not Ready.
func lsNotes(records []*v1alpha1.Cluster, joined []string) (list, notes []string) {
	for _, c := range records {
		switch {
		case !slices.Contains(joined, c.Name):
			notes = append(notes, fmt.Sprintf("%s is not on this machine: join it with `k8scmdr vpn join %s --config FILE` (from an admin's `vpn invite`), or `k8scmdr cluster kubeconfig %s` while its public endpoint is open", c.Name, c.Name, c.Name))
			continue
		case c.Status.Phase != "Ready":
			notes = append(notes, fmt.Sprintf("%s is %s, not Ready; `k8scmdr cluster ls` says more", c.Name, orDash(string(c.Status.Phase))))
		}
		list = append(list, c.Name)
	}
	for _, n := range joined {
		if !slices.Contains(list, n) {
			notes = append(notes, fmt.Sprintf("%s has a kubeconfig here but no record in the state bucket, so it is not listed; if it was deleted, remove kubeconfig/%s.yaml from k8scmdr's config directory", n, n))
		}
	}
	return list, notes
}

func listOn(ctx context.Context, cluster string) ([]sandbox.Row, error) {
	ce, err := coreEnv(ctx, cluster, io.Discard)
	if err != nil {
		return nil, err
	}
	defer ce.Close()
	e := &sandbox.Env{Core: ce, Log: io.Discard}
	rows, err := sandbox.List(ctx, e)
	if err != nil {
		return nil, err
	}
	return sandbox.Visible(ctx, e, rows)
}

func newExtend() *cobra.Command {
	var clusterName string
	var d time.Duration
	cmd := &cobra.Command{
		Use:   "extend NAME",
		Short: "Keep a sandbox for longer",
		Long:  "Sets the sandbox to be deleted --for from now, instead of when its ttl runs out.",
		Example: "  k8scmdr extend alice-myapp\n" +
			"  k8scmdr extend alice-myapp --for 72h",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if d <= 0 {
				return errors.New("--for must be positive")
			}
			ctx := cmd.Context()
			e, done, err := sandboxEnv(ctx, clusterName, cmd.ErrOrStderr(), nil, false)
			if err != nil {
				return err
			}
			defer done()
			at, err := sandbox.Extend(ctx, e, args[0], d)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "✓ %s is deleted at %s, in %s\n", args[0], at.Local().Format("Mon 2 Jan 15:04"), until(at))
			return nil
		},
	}
	cmd.Flags().StringVarP(&clusterName, "cluster", "c", "", "cluster (default: your only cluster)")
	cmd.Flags().DurationVar(&d, "for", sandbox.DefaultTTL, "how long from now")
	return cmd
}

func newStatus() *cobra.Command {
	var clusterName string
	cmd := &cobra.Command{
		Use:   "status NAME",
		Short: "Show a sandbox's workloads, pods, URLs and recent warnings",
		Long: "Shows one sandbox in detail: its URLs, when it expires, its workloads,\n" +
			"every pod and its state, recent warning events, and what it owns outside\n" +
			"its namespace (other namespaces and cluster-scoped objects). Start here\n" +
			"when a sandbox is not ready.",
		Example: "  k8scmdr status alice-myapp",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			e, done, err := sandboxEnv(ctx, clusterName, cmd.ErrOrStderr(), nil, false)
			if err != nil {
				return err
			}
			defer done()
			return writeStatus(ctx, e, args[0], cmd.OutOrStdout())
		},
	}
	cmd.Flags().StringVarP(&clusterName, "cluster", "c", "", "cluster (default: your only cluster)")
	return cmd
}

func newLogs() *cobra.Command {
	var (
		clusterName string
		follow      bool
		tail        int64
	)
	cmd := &cobra.Command{
		Use:   "logs NAME [POD-PREFIX]",
		Short: "Stream a sandbox's logs, every pod and container, or those whose name starts with POD-PREFIX",
		Long: "Prints the logs of every container in the sandbox, each line prefixed with\n" +
			"its pod and container, or only the pods whose name starts with POD-PREFIX.\n" +
			"With -f it keeps streaming the pods that were running when it started.",
		Example: "  k8scmdr logs alice-myapp\n" +
			"  k8scmdr logs alice-myapp api -f   # only pods named api*, and follow",
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			e, done, err := sandboxEnv(ctx, clusterName, cmd.ErrOrStderr(), nil, false)
			if err != nil {
				return err
			}
			defer done()
			pod := ""
			if len(args) == 2 {
				pod = args[1]
			}
			return sandbox.Logs(ctx, e, args[0], pod, follow, tail, cmd.OutOrStdout())
		},
	}
	cmd.Flags().StringVarP(&clusterName, "cluster", "c", "", "cluster (default: your only cluster)")
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "keep streaming")
	cmd.Flags().Int64Var(&tail, "tail", 50, "lines per container to start from (-1 for all)")
	return cmd
}

func writeStatus(ctx context.Context, e *sandbox.Env, name string, w io.Writer) error {
	st, err := sandbox.Status(ctx, e, name)
	if err != nil {
		return err
	}
	if urls, err := sandbox.URLs(ctx, e, name); err == nil && len(urls) > 0 {
		fmt.Fprintf(w, "URLs: %s\n", strings.Join(urls, "  "))
	}
	if at, err := sandbox.Expiry(ctx, e, name); err == nil {
		if at.IsZero() {
			fmt.Fprintln(w, "Expires: never")
		} else {
			fmt.Fprintf(w, "Expires: %s, at %s (`k8scmdr extend %s` keeps it longer)\n", expiry(at), at.Local().Format("Mon 2 Jan 15:04"), name)
			if time.Since(at) > reaperLate {
				fmt.Fprintln(w, overdueHint(e.Core.Cluster.Name, []string{name}))
			}
		}
	}
	fmt.Fprintln(w)
	t := newTable(w)
	fmt.Fprintln(t, "WORKLOAD\tREADY")
	for _, wl := range st.Workloads {
		state := fmt.Sprintf("%d/%d", wl.Ready, wl.Want)
		if wl.Failed {
			state += " failed"
		} else if wl.Done {
			state += " done"
		}
		fmt.Fprintf(t, "%s/%s\t%s\n", strings.ToLower(wl.Kind), wl.Name, state)
	}
	t.Flush()
	fmt.Fprintln(w)
	t = newTable(w)
	fmt.Fprintln(t, "POD\tPHASE\tREADY\tRESTARTS\tPROBLEM")
	for _, p := range st.Pods {
		fmt.Fprintf(t, "%s\t%s\t%v\t%d\t%s\n", p.Name, p.Phase, p.Ready, p.Restarts, orDash(p.Problem))
	}
	t.Flush()
	writeOwned(ctx, e, name, w)
	if len(st.Events) > 0 {
		fmt.Fprintln(w, "\nRecent warnings:")
		for _, ev := range st.Events {
			fmt.Fprintf(w, "  %s\n", ev)
		}
	}
	return nil
}

// writeOwned lists what the sandbox owns outside its namespace: namespaces
// its app made, and the cluster-scoped objects of its release.
func writeOwned(ctx context.Context, e *sandbox.Env, name string, w io.Writer) {
	x, err := sandbox.Owned(ctx, e, name)
	if err != nil {
		fmt.Fprintf(w, "\n(could not read everything the sandbox owns: %v)\n", err)
	}
	if len(x.Namespaces) > 0 {
		fmt.Fprintln(w)
		t := newTable(w)
		fmt.Fprintln(t, "OWNED NAMESPACE\tOWNER\tDOWN DELETES")
		for _, n := range x.Namespaces {
			del := "yes"
			if n.Keep != "" {
				del = "no: " + n.Keep
			}
			fmt.Fprintf(t, "%s\t%s\t%s\n", n.Name, orDash(n.Owner), del)
		}
		t.Flush()
	}
	if len(x.Objects) > 0 {
		fmt.Fprintln(w)
		t := newTable(w)
		fmt.Fprintln(t, "CLUSTER-SCOPED OBJECT")
		for _, o := range x.Objects {
			fmt.Fprintf(t, "%s/%s\n", strings.ToLower(o.Kind), o.Name)
		}
		t.Flush()
	}
}

// redeploy deploys a sandbox again as it was last brought up.
func redeploy(ctx context.Context, e *sandbox.Env, name string, cats []string, o sandbox.Options) (*sandbox.Result, error) {
	rec, err := sandbox.Get(ctx, e, name)
	if apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("no sandbox %s on %s; create it with `k8scmdr up`", name, e.Core.Cluster.Name)
	}
	if err != nil {
		return nil, err
	}
	proj, err := openProject(ctx, e, cats, rec.Sandbox.Spec.Project)
	if err != nil {
		return nil, err
	}
	o.Sandbox, o.SandboxDir, o.Project = rec.Sandbox, rec.SandboxDir, proj
	if err := ensureGateway(ctx, e, proj, ""); err != nil {
		return nil, err
	}
	return sandbox.Deploy(ctx, e, o)
}

// clusterNames are the clusters this machine has a kubeconfig for.
func clusterNames() []string {
	dir, err := config.Dir()
	if err != nil {
		return nil
	}
	all, _ := filepath.Glob(filepath.Join(dir, "kubeconfig", "*.yaml"))
	var names []string
	for _, p := range all {
		// A cluster name has no dot; NAME.vpn.yaml and NAME.as-ID.yaml are
		// other ways into cluster NAME, not clusters.
		if n := strings.TrimSuffix(filepath.Base(p), ".yaml"); !strings.Contains(n, ".") {
			names = append(names, n)
		}
	}
	return names
}

// tuiBackend drives the TUI's sandbox screens, one connection per cluster.

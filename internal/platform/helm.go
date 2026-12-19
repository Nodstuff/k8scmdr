package platform

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"helm.sh/helm/v4/pkg/action"
	chartapi "helm.sh/helm/v4/pkg/chart"
	"helm.sh/helm/v4/pkg/chart/loader"
	"helm.sh/helm/v4/pkg/cli"
	"helm.sh/helm/v4/pkg/kube"
	"helm.sh/helm/v4/pkg/postrenderer"
	"helm.sh/helm/v4/pkg/registry"
	ri "helm.sh/helm/v4/pkg/release"
	release "helm.sh/helm/v4/pkg/release/v1"
	"helm.sh/helm/v4/pkg/storage/driver"
	"k8s.io/cli-runtime/pkg/genericclioptions"
)

// apply is `helm upgrade --install --create-namespace --wait` for one
// component, through the Helm SDK so k8scmdr needs no helm binary.
func (in *Installer) apply(ctx context.Context, c Component) error {
	settings := in.settings()
	ns := c.Namespace
	flags := genericclioptions.NewConfigFlags(true)
	flags.KubeConfig = &in.Kubeconfig
	flags.Namespace = &ns

	cfg := action.NewConfiguration(action.ConfigurationSetLogger(slog.DiscardHandler))
	if err := cfg.Init(flags, ns, "secret"); err != nil {
		return err
	}
	rc, err := registry.NewClient(
		registry.ClientOptEnableCache(true),
		registry.ClientOptWriter(in.log()),
		registry.ClientOptCredentialsFile(settings.RegistryConfig),
	)
	if err != nil {
		return err
	}
	cfg.RegistryClient = rc

	path, err := in.locate(c, settings, rc)
	if err != nil {
		return err
	}
	ch, err := loader.Load(path)
	if err != nil {
		return err
	}
	return in.release(ctx, cfg, Release{Name: c.Release, Namespace: ns, Chart: ch, Values: values(c), OwnedOnly: c.OwnedOnly})
}

// Release is one chart to install or upgrade, already loaded.
type Release struct {
	Name      string
	Namespace string
	Chart     chartapi.Charter
	Values    map[string]any
	// PostRenderer edits the rendered manifests before they are applied.
	PostRenderer postrenderer.PostRenderer
	// Timeout overrides the Installer's, for charts with slow hooks.
	Timeout time.Duration
	// HooksOnly waits for hooks but not for the release's resources, as
	// `helm install` does without --wait. Charts whose workloads wait for
	// a post-install hook (migrations, say) never become ready under
	// --wait, which runs post-install hooks only once they are.
	HooksOnly bool
	// OwnedOnly refuses to upgrade a release k8scmdr did not install.
	OwnedOnly bool
}

// Helm names its server-side-apply field manager after the running binary
// unless told otherwise, so a k8scmdr binary under another file name would
// conflict with every field earlier runs applied.
func init() { kube.ManagedFieldsManager = "k8scmdr" }

// ManagedLabel marks the Helm releases k8scmdr installed, in the release's
// metadata (the labels on its storage Secret).
const ManagedLabel = "k8scmdr.dev/managed"

var managedLabels = map[string]string{ManagedLabel: "true"}

// ErrNotManaged is an upgrade refused because the release exists but
// k8scmdr did not install it.
var ErrNotManaged = errors.New("release not installed by k8scmdr")

// managed is whether rel carries ManagedLabel.
func managed(rel ri.Releaser) bool {
	r, ok := rel.(*release.Release)
	return ok && r.Labels[ManagedLabel] == "true"
}

// Managed says whether the release name exists in ns and whether k8scmdr
// installed it.
func (in *Installer) Managed(name, ns string) (exists, ours bool, err error) {
	flags := genericclioptions.NewConfigFlags(true)
	flags.KubeConfig = &in.Kubeconfig
	flags.Namespace = &ns
	cfg := action.NewConfiguration(action.ConfigurationSetLogger(slog.DiscardHandler))
	if err := cfg.Init(flags, ns, "secret"); err != nil {
		return false, false, err
	}
	hist := action.NewHistory(cfg)
	hist.Max = 1
	rels, err := hist.Run(name)
	if errors.Is(err, driver.ErrReleaseNotFound) {
		return false, false, nil
	}
	if err != nil || len(rels) == 0 {
		return false, false, err
	}
	return true, managed(rels[len(rels)-1]), nil
}

// ApplyRelease is `helm upgrade --install --wait` for a chart already in
// memory; the namespace must exist.
func (in *Installer) ApplyRelease(ctx context.Context, r Release) error {
	ns := r.Namespace
	flags := genericclioptions.NewConfigFlags(true)
	flags.KubeConfig = &in.Kubeconfig
	flags.Namespace = &ns
	cfg := action.NewConfiguration(action.ConfigurationSetLogger(slog.DiscardHandler))
	if err := cfg.Init(flags, ns, "secret"); err != nil {
		return err
	}
	return in.release(ctx, cfg, r)
}

// Uninstall removes a release and waits for its resources to go. A missing
// release is not an error.
func (in *Installer) Uninstall(ctx context.Context, name, ns string) error {
	flags := genericclioptions.NewConfigFlags(true)
	flags.KubeConfig = &in.Kubeconfig
	flags.Namespace = &ns
	cfg := action.NewConfiguration(action.ConfigurationSetLogger(slog.DiscardHandler))
	if err := cfg.Init(flags, ns, "secret"); err != nil {
		return err
	}
	u := action.NewUninstall(cfg)
	u.WaitStrategy = kube.StatusWatcherStrategy
	u.Timeout = 5 * time.Minute
	u.IgnoreNotFound = true
	_, err := u.Run(name)
	return err
}

func (in *Installer) release(ctx context.Context, cfg *action.Configuration, r Release) error {
	timeout := r.Timeout
	if timeout == 0 {
		timeout = in.Timeout
	}
	if timeout == 0 {
		timeout = 10 * time.Minute
	}
	ch, ns := r.Chart, r.Namespace
	vals := r.Values
	if vals == nil {
		vals = map[string]any{}
	}
	wait := kube.StatusWatcherStrategy
	if r.HooksOnly {
		wait = kube.HookOnlyStrategy
	}
	hist := action.NewHistory(cfg)
	hist.Max = 1
	rels, err := hist.Run(r.Name)
	if err == nil && r.OwnedOnly && len(rels) > 0 && !managed(rels[len(rels)-1]) {
		return fmt.Errorf("%w: %s in namespace %s was installed some other way; uninstall it, or leave it and turn off the k8scmdr setting that installs it", ErrNotManaged, r.Name, ns)
	}
	if err == nil {
		if err := in.unstick(cfg, r.Name, rels, timeout); err != nil {
			return err
		}
	}
	switch {
	case errors.Is(err, driver.ErrReleaseNotFound):
		i := action.NewInstall(cfg)
		i.ReleaseName = r.Name
		i.Namespace = ns
		i.CreateNamespace = true
		i.WaitStrategy = wait
		i.Timeout = timeout
		i.PostRenderer = r.PostRenderer
		i.Labels = managedLabels
		_, err = i.RunWithContext(ctx, ch, vals)
		return err
	case err != nil:
		return err
	default:
		u := action.NewUpgrade(cfg)
		u.Namespace = ns
		u.WaitStrategy = wait
		u.Timeout = timeout
		u.MaxHistory = 5
		u.PostRenderer = r.PostRenderer
		u.Labels = managedLabels
		_, err = u.RunWithContext(ctx, r.Name, ch, vals)
		return err
	}
}

// unstick recovers a release left pending by an install or upgrade that was
// killed part-way, which otherwise blocks every later one with "another
// operation is in progress": a pending upgrade or rollback is rolled back to
// the previous revision, a pending first install is uninstalled. A release
// pending for less than timeout may be another deploy still running, so it
// is left alone and unstick says to wait.
func (in *Installer) unstick(cfg *action.Configuration, name string, rels []ri.Releaser, timeout time.Duration) error {
	if len(rels) == 0 {
		return nil
	}
	rel, ok := rels[len(rels)-1].(*release.Release)
	if !ok || rel.Info == nil || !rel.Info.Status.IsPending() {
		return nil
	}
	if age := time.Since(rel.Info.LastDeployed); age < timeout {
		return fmt.Errorf("another operation on %s is in progress (%s, started %s ago); wait for it to finish, or try again in %s, when it counts as stuck and is undone",
			name, rel.Info.Status, age.Round(time.Second), (timeout - age).Round(time.Second))
	}
	fmt.Fprintf(in.log(), "platform: %s was left %s (revision %d); recovering\n", name, rel.Info.Status, rel.Version)
	if rel.Version <= 1 {
		u := action.NewUninstall(cfg)
		u.Timeout = timeout
		_, err := u.Run(name)
		return err
	}
	r := action.NewRollback(cfg)
	r.Timeout = timeout
	r.WaitStrategy = kube.HookOnlyStrategy // the upgrade that follows waits for the real state
	r.MaxHistory = 5
	return r.Run(name)
}

// locate returns a local path for the component's chart, downloading it
// into the cache if needed.
func (in *Installer) locate(c Component, settings *cli.EnvSettings, rc *registry.Client) (string, error) {
	if c.Chart == "" {
		files := c.Files
		if files == nil {
			files = PlatformChart()
		}
		dir := filepath.Join(in.CacheDir, "embedded", c.Release)
		if err := os.RemoveAll(dir); err != nil {
			return "", err
		}
		if err := extractChart(files, dir); err != nil {
			return "", err
		}
		return dir, nil
	}
	i := action.NewInstall(action.NewConfiguration())
	i.SetRegistryClient(rc)
	i.RepoURL = c.RepoURL
	i.Version = c.Version
	if strings.HasPrefix(c.Chart, "oci://") {
		i.RepoURL = ""
	}
	p, err := i.LocateChart(c.Chart, settings)
	if err != nil {
		return "", fmt.Errorf("fetching chart %s %s: %w", c.Chart, c.Version, err)
	}
	return p, nil
}

// settings keeps Helm's caches under k8scmdr's, apart from the user's own
// helm setup.
func (in *Installer) settings() *cli.EnvSettings {
	s := cli.New()
	s.RepositoryCache = filepath.Join(in.CacheDir, "repository")
	s.RepositoryConfig = filepath.Join(in.CacheDir, "repositories.yaml")
	s.RegistryConfig = filepath.Join(in.CacheDir, "registry.json")
	s.KubeConfig = in.Kubeconfig
	return s
}

func values(c Component) map[string]any {
	if c.Values == nil {
		return map[string]any{}
	}
	return c.Values
}

package project

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"helm.sh/helm/v4/pkg/action"
	chartapi "helm.sh/helm/v4/pkg/chart"
	"helm.sh/helm/v4/pkg/chart/loader"
	chartv2 "helm.sh/helm/v4/pkg/chart/v2"
	"helm.sh/helm/v4/pkg/cli"
	"helm.sh/helm/v4/pkg/downloader"
	"helm.sh/helm/v4/pkg/getter"
	"helm.sh/helm/v4/pkg/registry"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

// Fetcher gets charts and catalogues onto local disk. Git checkouts, OCI
// charts and chart dependencies are cached under CacheDir; a local path is
// read in place and never written to.
type Fetcher struct {
	CacheDir string
	// Log receives progress lines. Nil discards them.
	Log io.Writer
}

// Chart is a chart ready to load.
type Chart struct {
	// Chart is the loaded chart, dependencies included.
	Chart chartapi.Charter
	// Root is the source root that chart.valuesFiles are relative to. Empty
	// for OCI charts.
	Root string
	// Revision is the git commit or OCI version, for the record.
	Revision string
	// Kustomize is the kustomization directory when the Project uses one. The
	// Chart is then an empty, templateless chart that only carries the
	// release's name; the manifests come from a post-renderer.
	Kustomize string
}

func (f *Fetcher) log() io.Writer {
	if f.Log == nil {
		return io.Discard
	}
	return f.Log
}

// Chart fetches ref's chart. base resolves a relative source.path: the
// directory of the file that declared it.
func (f *Fetcher) Chart(ctx context.Context, ref v1alpha1.ChartRef, base string) (*Chart, error) {
	src := ref.Source
	var (
		out  Chart
		path string
	)
	switch {
	case src.Path != "":
		root, err := ResolvePath(src.Path, base)
		if err != nil {
			return nil, err
		}
		out.Root, out.Revision = root, gitRevision(ctx, root)
		path = filepath.Join(root, ref.Path)
	case src.Git != nil:
		// Check out only the chart and its values files: app repos can be
		// large.
		paths := append([]string{ref.Path}, ref.ValuesFiles...)
		root, commit, err := f.git(ctx, src.Git.URL, src.Git.Ref, paths...)
		if err != nil {
			return nil, err
		}
		out.Root, out.Revision = root, commit
		path = filepath.Join(root, ref.Path)
	case src.OCI != nil:
		p, err := f.oci(src.OCI)
		if err != nil {
			return nil, err
		}
		path = p
	default:
		return nil, errors.New("chart source sets none of path, git and oci")
	}
	ch, err := f.load(ctx, path)
	if err != nil {
		return nil, err
	}
	out.Chart = ch
	return &out, nil
}

// Kustomization fetches ref's source and returns it as a Chart with no
// templates, whose Kustomize field is the kustomization directory. A git
// source is checked out whole: a kustomization may use bases and components
// from anywhere in the repo (../../base), and finding them all would mean
// parsing every kustomization.yaml on the way.
func (f *Fetcher) Kustomization(ctx context.Context, name string, ref v1alpha1.KustomizeRef, base string) (*Chart, error) {
	src := ref.Source
	out := &Chart{}
	switch {
	case src.Path != "":
		root, err := ResolvePath(src.Path, base)
		if err != nil {
			return nil, err
		}
		out.Root, out.Revision = root, gitRevision(ctx, root)
	case src.Git != nil:
		root, commit, err := f.git(ctx, src.Git.URL, src.Git.Ref)
		if err != nil {
			return nil, err
		}
		out.Root, out.Revision = root, commit
	case src.OCI != nil:
		return nil, errors.New("a kustomization can't come from oci; use a path or git source")
	default:
		return nil, errors.New("kustomize source sets none of path and git")
	}
	dir := filepath.Join(out.Root, ref.Path)
	if rel, err := filepath.Rel(out.Root, dir); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("kustomize path %q is outside its source", ref.Path)
	}
	if _, err := os.Stat(filepath.Join(dir, "kustomization.yaml")); err != nil {
		var alt bool
		for _, n := range []string{"kustomization.yml", "Kustomization"} {
			if _, err := os.Stat(filepath.Join(dir, n)); err == nil {
				alt = true
			}
		}
		if !alt {
			return nil, fmt.Errorf("no kustomization.yaml in %s", dir)
		}
	}
	out.Kustomize = dir
	out.Chart = &chartv2.Chart{Metadata: &chartv2.Metadata{
		APIVersion: "v2", Name: name, Version: "0.0.0", Type: "application",
		Description: "kustomization " + dir + ", installed through Helm by k8scmdr",
	}}
	return out, nil
}

// ResolvePath makes a local path from a spec absolute: ~ is the home
// directory, and a relative path is relative to base when base is set.
func ResolvePath(p, base string) (string, error) {
	if strings.HasPrefix(p, "~") {
		return expandHome(p)
	}
	if !filepath.IsAbs(p) && base != "" {
		p = filepath.Join(base, p)
	}
	return filepath.Abs(p)
}

// gitRevision describes a local checkout's commit, with -dirty when it has
// changes. Empty when path is not in a git repo.
func gitRevision(ctx context.Context, path string) string {
	out, err := exec.CommandContext(ctx, "git", "-C", path, "describe", "--always", "--dirty", "--abbrev=12").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// git fetches rev (a branch, tag or commit) of url into the cache and checks
// it out: only the given paths when there are any, else everything. It
// returns the checkout and the commit. Blobs are fetched lazily (a partial
// clone), so a sparse checkout of a big repo stays small.
func (f *Fetcher) git(ctx context.Context, url, rev string, paths ...string) (string, string, error) {
	if rev == "" {
		rev = "main"
	}
	dir := filepath.Join(f.CacheDir, "git", hash(url))
	run := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
		}
		return strings.TrimSpace(string(out)), nil
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", "", err
		}
		if _, err := run("init", "-q"); err != nil {
			return "", "", err
		}
		if _, err := run("remote", "add", "origin", url); err != nil {
			return "", "", err
		}
	}
	fmt.Fprintf(f.log(), "fetching %s@%s\n", url, rev)
	if _, err := run("fetch", "-q", "--depth", "1", "--filter=blob:none", "origin", rev); err != nil {
		return "", "", err
	}
	if len(paths) > 0 {
		args := []string{"sparse-checkout", "set", "--no-cone"}
		for _, p := range paths {
			args = append(args, "/"+strings.TrimPrefix(filepath.ToSlash(filepath.Clean(p)), "/"))
		}
		if _, err := run(args...); err != nil {
			return "", "", err
		}
	} else if _, err := run("sparse-checkout", "disable"); err != nil {
		return "", "", err
	}
	if _, err := run("checkout", "-q", "--force", "--detach", "FETCH_HEAD"); err != nil {
		return "", "", err
	}
	if _, err := run("clean", "-qfdx"); err != nil {
		return "", "", err
	}
	commit, err := run("rev-parse", "HEAD")
	if err != nil {
		return "", "", err
	}
	return dir, commit, nil
}

func (f *Fetcher) settings() *cli.EnvSettings {
	s := cli.New()
	s.RepositoryCache = filepath.Join(f.CacheDir, "helm", "repository")
	s.RepositoryConfig = filepath.Join(f.CacheDir, "helm", "repositories.yaml")
	s.RegistryConfig = filepath.Join(f.CacheDir, "helm", "registry.json")
	s.ContentCache = filepath.Join(f.CacheDir, "helm", "content")
	return s
}

func (f *Fetcher) registry() (*registry.Client, error) {
	return registry.NewClient(
		registry.ClientOptEnableCache(true),
		registry.ClientOptWriter(f.log()),
		registry.ClientOptCredentialsFile(f.settings().RegistryConfig),
	)
}

func (f *Fetcher) oci(o *v1alpha1.OCISource) (string, error) {
	rc, err := f.registry()
	if err != nil {
		return "", err
	}
	i := action.NewInstall(action.NewConfiguration())
	i.SetRegistryClient(rc)
	i.Version = o.Version
	p, err := i.LocateChart(o.Ref, f.settings())
	if err != nil {
		return "", fmt.Errorf("fetching chart %s %s: %w", o.Ref, o.Version, err)
	}
	return p, nil
}

// load loads the chart at path. When dependencies listed in Chart.yaml are
// missing from charts/, it copies the chart into the cache and downloads them
// there, so a local checkout is never modified.
func (f *Fetcher) load(ctx context.Context, path string) (chartapi.Charter, error) {
	ch, err := loader.Load(path)
	if err != nil {
		return nil, fmt.Errorf("loading chart %s: %w", path, err)
	}
	ac, err := chartapi.NewAccessor(ch)
	if err != nil {
		return nil, err
	}
	req := ac.MetaDependencies()
	if len(req) == 0 || action.CheckDependencies(ch, req) == nil {
		return ch, nil
	}
	if fi, err := os.Stat(path); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("chart %s is missing dependencies: %w", path, action.CheckDependencies(ch, req))
	}
	dir := filepath.Join(f.CacheDir, "charts", hash(path))
	if err := os.RemoveAll(dir); err != nil {
		return nil, err
	}
	if err := os.CopyFS(dir, os.DirFS(path)); err != nil {
		return nil, fmt.Errorf("copying chart: %w", err)
	}
	rc, err := f.registry()
	if err != nil {
		return nil, err
	}
	s := f.settings()
	m := &downloader.Manager{
		Out:              f.log(),
		ChartPath:        dir,
		Getters:          getter.All(s),
		RegistryClient:   rc,
		RepositoryConfig: s.RepositoryConfig,
		RepositoryCache:  s.RepositoryCache,
		ContentCache:     s.ContentCache,
	}
	fmt.Fprintf(f.log(), "fetching dependencies of %s\n", ac.Name())
	build := m.Build
	if _, err := os.Stat(filepath.Join(dir, "Chart.lock")); errors.Is(err, fs.ErrNotExist) {
		build = m.Update
	}
	if err := build(); err != nil {
		return nil, fmt.Errorf("fetching dependencies of %s: %w", ac.Name(), err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return loader.Load(dir)
}

func hash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

// Describe is the chart's name and version.
func (c *Chart) Describe() string {
	if c.Kustomize != "" {
		if rel, err := filepath.Rel(c.Root, c.Kustomize); err == nil && rel != "." {
			return "kustomize " + rel
		}
		return "kustomize ."
	}
	ac, err := chartapi.NewAccessor(c.Chart)
	if err != nil {
		return "?"
	}
	v, _ := ac.MetadataAsMap()["Version"].(string)
	return strings.TrimSpace(ac.Name() + " " + v)
}

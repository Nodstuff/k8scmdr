package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Nodstuff/k8scmdr/internal/config"
	"github.com/Nodstuff/k8scmdr/internal/core"
	"github.com/Nodstuff/k8scmdr/internal/project"
	"github.com/Nodstuff/k8scmdr/internal/sandbox"
	"github.com/Nodstuff/k8scmdr/internal/tui"
)

// tuiBackend connects the TUI to the same code the CLI runs.
func tuiBackend() tui.Backend {
	var mu sync.Mutex
	envs := map[string]*sandbox.Env{}
	env := func(ctx context.Context, cluster string) (*sandbox.Env, error) {
		mu.Lock()
		defer mu.Unlock()
		if e, ok := envs[cluster]; ok {
			return e, nil
		}
		e, _, err := sandboxEnv(ctx, cluster, io.Discard, nil, false)
		if err != nil {
			return nil, err
		}
		envs[cluster] = e
		return e, nil
	}
	// withLog is e writing its progress to w, for one action.
	withLog := func(e *sandbox.Env, w io.Writer) *sandbox.Env {
		ce := *e.Core
		ce.Log = w
		return &sandbox.Env{Core: &ce, Fetcher: e.Fetcher, Log: w, Scope: e.Scope}
	}
	deployed := func(ctx context.Context, e *sandbox.Env, name string, res *sandbox.Result) tui.Deployed {
		d := tui.Deployed{URLs: res.URLs, ExpiresAt: res.ExpiresAt}
		if len(res.Login) == 2 {
			d.Login = &tui.Login{Email: res.Login[0], Password: res.Login[1]}
		}
		return d
	}

	be := tui.Backend{
		User:     currentUser(),
		Clusters: listClusterRows,
		Sandboxes: func(ctx context.Context) ([]tui.SandboxRow, error) {
			var out []tui.SandboxRow
			var errs []error
			for _, c := range clusterNames() {
				e, err := env(ctx, c)
				if err != nil {
					errs = append(errs, fmt.Errorf("%s: %w", c, err))
					continue
				}
				rows, err := sandbox.List(ctx, e)
				if err == nil {
					rows, err = sandbox.Visible(ctx, e, rows)
				}
				var me string
				if err == nil {
					me, err = sandbox.Me(ctx, e)
				}
				if err != nil {
					errs = append(errs, fmt.Errorf("%s: %w", c, err))
					continue
				}
				for _, r := range rows {
					out = append(out, tui.SandboxRow{Cluster: c, Name: r.Name, Project: r.Project, Owner: r.Owner,
						Phase: r.Phase(), Ready: r.Ready, Total: r.Total, DeployedAt: r.DeployedAt,
						ExpiresAt: r.ExpiresAt, Problem: r.Problem, Mine: r.Owner == me})
				}
			}
			return out, errors.Join(errs...)
		},
		Detail: func(ctx context.Context, cluster, name string) (tui.Detail, error) {
			e, err := env(ctx, cluster)
			if err != nil {
				return tui.Detail{}, err
			}
			return sandboxDetail(ctx, e, name)
		},
		Logs: func(ctx context.Context, cluster, name string, w io.Writer) error {
			e, err := env(ctx, cluster)
			if err != nil {
				return err
			}
			return sandbox.Logs(ctx, e, name, "", true, 200, w)
		},
		Deploy: func(ctx context.Context, cluster, name string, w io.Writer) (tui.Deployed, error) {
			e, err := env(ctx, cluster)
			if err != nil {
				return tui.Deployed{}, err
			}
			el := withLog(e, w)
			res, err := redeploy(ctx, el, name, nil, sandbox.Options{})
			if err != nil {
				return tui.Deployed{}, err
			}
			return deployed(ctx, el, name, res), nil
		},
		Create: func(ctx context.Context, n tui.NewSandbox, w io.Writer) (tui.Deployed, error) {
			e, err := env(ctx, n.Cluster)
			if err != nil {
				return tui.Deployed{}, err
			}
			el := withLog(e, w)
			o := upOpts{ttl: n.TTL, gateway: n.Gateway}
			o.project, o.name, o.source, o.addons = n.Project, n.Name, n.Source, n.Addons
			for _, svc := range slices.Sorted(maps.Keys(n.Core)) {
				o.core = append(o.core, svc+"="+n.Core[svc])
			}
			s, res, err := upWith(ctx, el, o, nil, "")
			if err != nil {
				return tui.Deployed{}, err
			}
			if n.Source != "" {
				rememberSource(n.Project, n.Source)
			}
			return deployed(ctx, el, s.Name, res), nil
		},
		Down: func(ctx context.Context, cluster, name string, w io.Writer) error {
			e, err := env(ctx, cluster)
			if err != nil {
				return err
			}
			return sandbox.Down(ctx, withLog(e, w), name)
		},
		Extend: func(ctx context.Context, cluster, name string, d time.Duration) (time.Time, error) {
			e, err := env(ctx, cluster)
			if err != nil {
				return time.Time{}, err
			}
			return sandbox.Extend(ctx, e, name, d)
		},
		Projects:     listProjects,
		ValidateName: core.ValidateName,
		OpenURL:      openURL,
	}
	if _, err := exec.LookPath("pbcopy"); err == nil {
		be.Copy = func(s string) error {
			cmd := exec.Command("pbcopy")
			cmd.Stdin = strings.NewReader(s)
			return cmd.Run()
		}
	}
	return be
}

// sandboxDetail gathers what the TUI shows about one sandbox.
func sandboxDetail(ctx context.Context, e *sandbox.Env, name string) (tui.Detail, error) {
	st, err := sandbox.Status(ctx, e, name)
	if err != nil {
		return tui.Detail{}, err
	}
	var d tui.Detail
	for _, w := range st.Workloads {
		d.Workloads = append(d.Workloads, tui.Workload{Kind: w.Kind, Name: w.Name, Ready: int(w.Ready), Want: int(w.Want), Done: w.Done, Failed: w.Failed})
	}
	for _, p := range st.Pods {
		d.Pods = append(d.Pods, tui.Pod{Name: p.Name, Phase: p.Phase, Ready: p.Ready, Restarts: int(p.Restarts), Problem: p.Problem, Job: p.Job})
	}
	d.Events = st.Events
	d.URLs, _ = sandbox.URLs(ctx, e, name)
	d.ExpiresAt, _ = sandbox.Expiry(ctx, e, name)
	if rec, err := sandbox.Get(ctx, e, name); err == nil && rec.Sandbox != nil {
		d.Project, d.Addons = rec.Sandbox.Spec.Project, rec.Sandbox.Spec.Addons
		if src := rec.Sandbox.Spec.Source; src != nil && src.Path != "" {
			d.Source = tildeHome(src.Path)
		}
	}
	if t, err := core.GetTenant(ctx, e.Core, name); err == nil && len(t.For("dex")) > 0 {
		if email, pw, err := core.DexAdmin(ctx, e.Core); err == nil {
			d.Login = &tui.Login{Email: email, Password: pw}
		}
	}
	return d, nil
}

// listProjects reads every Project in the configured catalogues.
func listProjects(ctx context.Context) ([]tui.Project, error) {
	f, refs, err := fetcher(nil, io.Discard, false)
	if err != nil {
		return nil, err
	}
	cats, err := f.OpenCatalogues(ctx, refs)
	if err != nil {
		return nil, err
	}
	recent := recentSources()
	var out []tui.Project
	for _, c := range cats {
		entries, err := c.List()
		if err != nil {
			return nil, fmt.Errorf("catalogue %s: %w", c.Ref, err)
		}
		for _, en := range entries {
			out = append(out, tuiProject(en, catalogueLabel(c), recent))
		}
	}
	slices.SortFunc(out, func(a, b tui.Project) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func tuiProject(en project.Entry, catalogue string, recent map[string]string) tui.Project {
	p := en.Project
	tp := tui.Project{Name: p.Name, Catalogue: catalogue, Builds: len(p.Spec.Images) > 0, Source: tildeHome(recent[p.Name]), Gateway: string(p.Spec.Gateway)}
	for _, name := range slices.Sorted(maps.Keys(p.Spec.Addons)) {
		a := p.Spec.Addons[name]
		tp.Addons = append(tp.Addons, tui.Addon{Name: name, Description: a.Description, Requires: a.Requires})
	}
	for _, svc := range slices.Sorted(maps.Keys(p.Spec.Core)) {
		c := p.Spec.Core[svc]
		var modes []string
		if c.Tenant != nil {
			modes = append(modes, "tenant")
		}
		if c.Own != nil {
			modes = append(modes, "own")
		}
		if c.Main != nil {
			modes = append(modes, "main")
		}
		if len(modes) > 1 {
			tp.Core = append(tp.Core, tui.CoreChoice{Service: svc, Modes: modes, Default: modes[0]})
		}
	}
	return tp
}

// catalogueLabel names a catalogue briefly: its directory or repo name.
func catalogueLabel(c project.Catalogue) string {
	ref, _, _ := strings.Cut(c.Ref, "#")
	return strings.TrimSuffix(filepath.Base(ref), ".git")
}

func currentUser() string {
	u, err := user.Current()
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Username)
}

func openURL(u string) error {
	name := "xdg-open"
	if runtime.GOOS == "darwin" {
		name = "open"
	}
	return exec.Command(name, u).Start()
}

func tildeHome(p string) string {
	if h, err := os.UserHomeDir(); err == nil && strings.HasPrefix(p, h+"/") {
		return "~" + strings.TrimPrefix(p, h)
	}
	return p
}

// The TUI suggests the checkout each Project was last built from.
func recentFile() string {
	dir, err := config.Dir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "recent-sources.json")
}

func recentSources() map[string]string {
	m := map[string]string{}
	if b, err := os.ReadFile(recentFile()); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

func rememberSource(project, source string) {
	m := recentSources()
	m[project] = source
	if b, err := json.MarshalIndent(m, "", "  "); err == nil {
		_ = os.WriteFile(recentFile(), b, 0o600)
	}
}

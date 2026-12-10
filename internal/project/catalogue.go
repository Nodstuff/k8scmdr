// Package project turns a Sandbox, and the Project it names, into a Helm
// release: it finds the Project in a catalogue, fetches the chart, layers the
// values and renders the manifests offline so they can be checked before
// anything is installed.
package project

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/spec"
)

// Entry is a Project and the directory it was read from, which its
// valuesFiles are relative to.
type Entry struct {
	Project *v1alpha1.Project
	Dir     string
}

// Catalogue is a directory, or a git repository, of projects/<name>/project.yaml.
type Catalogue struct {
	// Ref is a local directory or a git URL, optionally with #ref.
	Ref string
	// Dir is where Ref was found or cloned.
	Dir string
}

// OpenCatalogues resolves each ref to a local directory, cloning git URLs into
// the fetcher's cache.
func (f *Fetcher) OpenCatalogues(ctx context.Context, refs []string) ([]Catalogue, error) {
	var out []Catalogue
	for _, ref := range refs {
		dir, err := f.catalogueDir(ctx, ref)
		if err != nil {
			return nil, fmt.Errorf("catalogue %s: %w", ref, err)
		}
		out = append(out, Catalogue{Ref: ref, Dir: dir})
	}
	return out, nil
}

func (f *Fetcher) catalogueDir(ctx context.Context, ref string) (string, error) {
	if !isGitURL(ref) {
		return expandHome(ref)
	}
	url, rev, _ := strings.Cut(ref, "#")
	if rev == "" {
		rev = "main"
	}
	dir, _, err := f.git(ctx, url, rev)
	return dir, err
}

// List reads every Project in the catalogue, sorted by name.
func (c Catalogue) List() ([]Entry, error) {
	files, err := filepath.Glob(filepath.Join(c.Dir, "projects", "*", "project.yaml"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var out []Entry
	for _, f := range files {
		e, err := LoadFile(f)
		if err != nil {
			return nil, err
		}
		if want := filepath.Base(filepath.Dir(f)); e.Project.Name != want {
			return nil, fmt.Errorf("%s: Project is named %q but its directory is %q", f, e.Project.Name, want)
		}
		out = append(out, e)
	}
	return out, nil
}

// Find returns the named Project from the first catalogue that has it.
func Find(cats []Catalogue, name string) (Entry, error) {
	if len(cats) == 0 {
		return Entry{}, errors.New("no catalogues configured: add catalogues: [DIR or git URL] to the k8scmdr config, or pass --catalogue")
	}
	for _, c := range cats {
		f := filepath.Join(c.Dir, "projects", name, "project.yaml")
		if _, err := os.Stat(f); err == nil {
			return LoadFile(f)
		}
	}
	var refs []string
	for _, c := range cats {
		refs = append(refs, c.Ref)
	}
	return Entry{}, fmt.Errorf("no project %q in %s", name, strings.Join(refs, ", "))
}

// LoadFile reads and validates one Project file.
func LoadFile(path string) (Entry, error) {
	fh, err := os.Open(path)
	if err != nil {
		return Entry{}, err
	}
	defer fh.Close()
	docs, err := spec.Parse(fh)
	if err != nil {
		return Entry{}, fmt.Errorf("%s: %w", path, err)
	}
	if len(docs) != 1 {
		return Entry{}, fmt.Errorf("%s: want one Project, found %d documents", path, len(docs))
	}
	p, ok := docs[0].Object.(*v1alpha1.Project)
	if !ok {
		return Entry{}, fmt.Errorf("%s: want a Project, found a %s", path, docs[0].Kind)
	}
	abs, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		return Entry{}, err
	}
	return Entry{Project: p, Dir: abs}, nil
}

func expandHome(p string) (string, error) {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		p = filepath.Join(home, strings.TrimPrefix(p, "~"))
	}
	return filepath.Abs(p)
}

func isGitURL(s string) bool {
	return strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "ssh://") ||
		strings.HasPrefix(s, "git@") || strings.HasPrefix(s, "file://")
}

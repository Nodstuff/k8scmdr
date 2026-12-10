package project

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

// kdemo prepares the kdemo Project with its overlay at path (the Project's
// own when empty) and a build of each named image.
func kdemo(t *testing.T, path string, build ...v1alpha1.ImageBuild) (*Plan, error) {
	t.Helper()
	cats := []Catalogue{{Ref: "testdata/kustomize-catalogue", Dir: "testdata/kustomize-catalogue"}}
	e, err := Find(cats, "kdemo")
	if err != nil {
		t.Fatal(err)
	}
	if path != "" {
		e.Project.Spec.Kustomize.Path = path
	}
	s := &v1alpha1.Sandbox{
		ObjectMeta: metav1.ObjectMeta{Name: "pr-1"},
		Spec:       v1alpha1.SandboxSpec{Project: "kdemo", Build: build},
	}
	d, err := Placeholders(NewData(s.Name, "me", "dev", "dev.sbx.example.com"), &e, s)
	if err != nil {
		t.Fatal(err)
	}
	return Prepare(context.Background(), &Fetcher{CacheDir: t.TempDir()}, Input{Sandbox: s, Project: &e, Data: d})
}

func TestKustomizeProjectRenders(t *testing.T) {
	p, err := kdemo(t, "", v1alpha1.ImageBuild{Name: "app"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Release != "kdemo" || p.Namespace != "sbx-pr-1" || p.Chart.Kustomize == "" {
		t.Errorf("release %s in %s, kustomize %q", p.Release, p.Namespace, p.Chart.Kustomize)
	}
	if len(p.Values) != 0 {
		t.Errorf("a kustomize Project has no values, got %v", p.Values)
	}
	if got := p.Chart.Describe(); got != "kustomize overlays/sandbox" {
		t.Errorf("describe = %q", got)
	}
	if len(p.Secrets["db"]["password"]) != 52 {
		t.Errorf("secrets = %v", p.Secrets)
	}

	r, err := Render(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	for _, k := range r.Kinds() {
		kinds[k.Kind] = k.Count
	}
	if kinds["Deployment"] != 1 || kinds["CronJob"] != 1 || kinds["Service"] != 1 || len(r.Objects) != 3 {
		t.Errorf("objects = %v", r.Objects)
	}
	// The overlay's patch and label, and the component, are in.
	for _, want := range []string{"replicas: 1", "env: sandbox", "name: sweep"} {
		if !strings.Contains(r.Manifest, want) {
			t.Errorf("manifest lacks %q:\n%s", want, r.Manifest)
		}
	}
	// Every app image, init containers and the component's CronJob included,
	// is the pushed one; the proxy image is not ours and stays.
	const pushed = "registry.dev.sbx.example.com/pr-1/app:render"
	if n := strings.Count(r.Manifest, "image: "+pushed); n != 4 {
		t.Errorf("%d images rewritten, want 4:\n%s", n, r.Manifest)
	}
	if strings.Contains(r.Manifest, "org/app:1.0") {
		t.Errorf("an app image was not rewritten:\n%s", r.Manifest)
	}
	if !strings.Contains(r.Manifest, "image: example.com/org/proxy:2") {
		t.Errorf("the proxy image changed:\n%s", r.Manifest)
	}
	// The drop rule removed the debug Service, and was used.
	if len(r.Dropped) != 1 || r.Dropped[0].Name != "debug" || len(r.UnusedDrops) != 0 {
		t.Errorf("dropped %v, unused %v", r.Dropped, r.UnusedDrops)
	}
	// The same check as for a chart.
	if probs := Check(r, p.Namespace, nil); len(probs) != 0 {
		t.Errorf("problems = %v", probs)
	}
}

func TestKustomizeProjectWithoutBuilds(t *testing.T) {
	p, err := kdemo(t, "")
	if err != nil {
		t.Fatal(err)
	}
	r, err := Render(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.Manifest, "image: example.com/org/app:1.0") {
		t.Errorf("images should be as written:\n%s", r.Manifest)
	}
}

func TestKustomizeCheckFindsClusterScope(t *testing.T) {
	p, err := kdemo(t, "overlays/clusterwide")
	if err != nil {
		t.Fatal(err)
	}
	r, err := Render(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	probs := Check(r, p.Namespace, nil)
	if len(probs) != 2 || probs[0].Object.Kind != "ClusterRole" || !strings.Contains(probs[0].Reason, "cluster-scoped") ||
		probs[1].Object.Kind != "ConfigMap" || !strings.Contains(probs[1].Reason, "outside the sandbox") {
		t.Errorf("problems = %v", probs)
	}
}

func TestKustomizeNeedsAKustomization(t *testing.T) {
	f := &Fetcher{CacheDir: t.TempDir()}
	_, err := f.Kustomization(context.Background(), "x", v1alpha1.KustomizeRef{
		Source: v1alpha1.ChartSource{Path: "testdata/kustomize"}, Path: "overlays/nope",
	}, "")
	if err == nil || !strings.Contains(err.Error(), "no kustomization.yaml") {
		t.Errorf("err = %v", err)
	}
	_, err = f.Kustomization(context.Background(), "x", v1alpha1.KustomizeRef{
		Source: v1alpha1.ChartSource{Path: "testdata/kustomize"}, Path: "../chart",
	}, "")
	if err == nil || !strings.Contains(err.Error(), "outside its source") {
		t.Errorf("err = %v", err)
	}
	_, err = f.Kustomization(context.Background(), "x", v1alpha1.KustomizeRef{
		Source: v1alpha1.ChartSource{OCI: &v1alpha1.OCISource{Ref: "oci://example.com/x"}},
	}, "")
	if err == nil || !strings.Contains(err.Error(), "oci") {
		t.Errorf("err = %v", err)
	}
}

func TestKustomizeProjectRejectsHelmValues(t *testing.T) {
	e := &Entry{Project: &v1alpha1.Project{}}
	e.Project.Name = "kdemo"
	e.Project.Spec.Kustomize = &v1alpha1.KustomizeRef{Source: v1alpha1.ChartSource{Path: "testdata/kustomize"}}
	e.Project.Spec.Always = &v1alpha1.Wiring{Enable: []string{"x"}}
	s := &v1alpha1.Sandbox{ObjectMeta: metav1.ObjectMeta{Name: "pr-1"}, Spec: v1alpha1.SandboxSpec{Project: "kdemo"}}
	_, err := Prepare(context.Background(), &Fetcher{CacheDir: t.TempDir()}, Input{Sandbox: s, Project: e, Data: NewData("pr-1", "me", "dev", "d.example.com")})
	if err == nil || !strings.Contains(err.Error(), "spec.always.enable: kustomize Projects have no Helm values") {
		t.Errorf("err = %v", err)
	}
}

const workloads = `apiVersion: apps/v1
kind: StatefulSet
metadata: {name: db}
spec:
  template:
    spec:
      initContainers:
        - {name: init, image: "registry.example.com:5000/org/app:v1"}
      containers:
        - {name: main, image: "registry.example.com:5000/org/app@sha256:abc"}
---
apiVersion: apps/v1
kind: DaemonSet
metadata: {name: ds}
spec:
  template:
    spec:
      containers:
        - {name: main, image: "example.com/org/app"}
---
apiVersion: batch/v1
kind: Job
metadata: {name: job}
spec:
  template:
    spec:
      initContainers:
        - {name: init, image: "example.com/org/app:1"}
      containers:
        - {name: main, image: "example.com/org/other:1"}
---
apiVersion: v1
kind: Pod
metadata: {name: pod}
spec:
  initContainers:
    - {name: init, image: "example.com/org/app:1"}
  containers:
    - {name: main, image: "example.com/org/app:1"}
---
apiVersion: v1
kind: ConfigMap
metadata: {name: cm}
data:
  image: "example.com/org/app:1"
`

func TestRewriteImages(t *testing.T) {
	const ref = "push.example.com/sbx/app:abc"
	for name, tc := range map[string]struct {
		rules []ImageRewrite
		want  int
	}{
		// Containers and init containers of every workload kind, whatever
		// the tag, a digest or a registry port; not the ConfigMap's data.
		"match":        {[]ImageRewrite{{Name: "app", Match: "example.com/org/app", Ref: ref}}, 4},
		"match port":   {[]ImageRewrite{{Name: "app", Match: "registry.example.com:5000/org/app", Ref: ref}}, 2},
		"default name": {[]ImageRewrite{{Name: "app", Ref: ref}}, 6},
		"other name":   {[]ImageRewrite{{Name: "ap", Ref: ref}}, 0},
		"none":         {nil, 0},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := rewriteImages(workloads, tc.rules)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Count(out, ref); got != tc.want {
				t.Errorf("%d images rewritten, want %d:\n%s", got, tc.want, out)
			}
			if !strings.Contains(out, "example.com/org/other:1") {
				t.Errorf("an unrelated image changed:\n%s", out)
			}
		})
	}
}

func TestImageRepository(t *testing.T) {
	for in, want := range map[string]string{
		"app":                           "app",
		"app:1":                         "app",
		"example.com/org/app:1":         "example.com/org/app",
		"localhost:5000/app":            "localhost:5000/app",
		"localhost:5000/app:1@sha256:a": "localhost:5000/app",
		"example.com/app@sha256:abc":    "example.com/app",
	} {
		if got := imageRepository(in); got != want {
			t.Errorf("imageRepository(%q) = %q, want %q", in, got, want)
		}
	}
}

// A kustomize Project gets the same cluster-scoped allowlist and labels as
// a chart: both run through one post-renderer chain.
func TestKustomizeClusterScopedAllowed(t *testing.T) {
	cats := []Catalogue{{Ref: "testdata/kustomize-catalogue", Dir: "testdata/kustomize-catalogue"}}
	e, err := Find(cats, "kdemo")
	if err != nil {
		t.Fatal(err)
	}
	e.Project.Spec.Kustomize.Path = "overlays/clusterwide"
	e.Project.Spec.ClusterScoped = []v1alpha1.ObjectSelector{{Kind: "ClusterRole"}}
	s := &v1alpha1.Sandbox{ObjectMeta: metav1.ObjectMeta{Name: "pr-1"}, Spec: v1alpha1.SandboxSpec{Project: "kdemo"}}
	d, err := Placeholders(NewData(s.Name, "me", "dev", "dev.sbx.example.com"), &e, s)
	if err != nil {
		t.Fatal(err)
	}
	p, err := Prepare(context.Background(), &Fetcher{CacheDir: t.TempDir()}, Input{Sandbox: s, Project: &e, Data: d})
	if err != nil {
		t.Fatal(err)
	}
	r, err := Render(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	probs := Check(r, p.Namespace, nil)
	if len(probs) != 1 || probs[0].Object.Kind != "ConfigMap" {
		t.Errorf("want only the ConfigMap in another namespace refused, got %v", probs)
	}
	if !strings.Contains(r.Manifest, "k8scmdr.dev/sandbox: pr-1") {
		t.Errorf("the allowed ClusterRole is not labelled with its sandbox:\n%s", r.Manifest)
	}
}

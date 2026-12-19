package sandbox

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/build"
)

func TestMergedKeepsProjectBuild(t *testing.T) {
	def := v1alpha1.ImageBuild{Name: "ui", Context: "web", Prepare: []string{"make", "dist"}, RepositoryKey: "ui.image.repository"}
	got := merged(def, v1alpha1.ImageBuild{Name: "ui"})
	if got.Context != "web" || len(got.Prepare) != 2 || got.RepositoryKey == "" {
		t.Fatalf("a bare sandbox entry should take the project's build: %+v", got)
	}
	got = merged(def, v1alpha1.ImageBuild{Name: "ui", Context: "other"})
	if got.Context != "other" {
		t.Fatalf("the sandbox's context should win: %+v", got)
	}
}

func TestLabelValue(t *testing.T) {
	for in, want := range map[string]string{"carol": "carol", "carol@x.com": "carol_x.com", "-a-": "a"} {
		if got := labelValue(in); got != want {
			t.Errorf("labelValue(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRepoPaths(t *testing.T) {
	got := repoPaths(map[string]build.Image{
		"api": {Repository: "registry.c.z/tom/api", Tag: "a"},
		"ui":  {Repository: "registry.c.z/tom/ui", Tag: "b"},
		"dup": {Repository: "registry.c.z/tom/api", Tag: "c"},
		"bad": {Repository: "nohost"},
	})
	if strings.Join(got, ",") != "tom/api,tom/ui" {
		t.Fatalf("repoPaths = %v", got)
	}
}

func TestDeployRefusesASandboxOfAnotherProject(t *testing.T) {
	prev := &v1alpha1.Sandbox{Spec: v1alpha1.SandboxSpec{Project: "billing-api", Owner: "alice"}}
	f := newFixture(t, "alice", Record{Release: "demo", Sandbox: prev}, ownNS())
	s := &v1alpha1.Sandbox{ObjectMeta: metav1.ObjectMeta{Name: "app"}, Spec: v1alpha1.SandboxSpec{Project: "billing-worker"}}
	_, err := Deploy(context.Background(), f.e, Options{Sandbox: s})
	if err == nil || !strings.Contains(err.Error(), `runs project "billing-api"`) || !strings.Contains(err.Error(), "--name") {
		t.Fatalf("err = %v, want a refusal naming the other project and --name", err)
	}
	ns, err := f.k.CoreV1().Namespaces().Get(context.Background(), "sbx-app", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ns.Annotations[AnnotationExpiresAt]; ok {
		t.Error("the namespace was changed before the refusal")
	}
}

func TestSourceDirExpandsHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	s := &v1alpha1.Sandbox{Spec: v1alpha1.SandboxSpec{Chart: &v1alpha1.ChartRef{Source: v1alpha1.ChartSource{Path: "~/src/podinfo"}}}}
	got, err := sourceDir(s, "/elsewhere")
	if err != nil || got != filepath.Join(home, "src/podinfo") {
		t.Fatalf("sourceDir = %q, %v; want %s/src/podinfo", got, err, home)
	}
}

func TestBuildImagesPreparesFirstThenBuildsAFewAtOnce(t *testing.T) {
	bin, src := t.TempDir(), t.TempDir()
	trace := filepath.Join(t.TempDir(), "trace")
	fake := "#!/bin/sh\necho start >> " + trace + "\nsleep 0.3\necho end >> " + trace + "\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	var builds []v1alpha1.ImageBuild
	for i := range 5 {
		builds = append(builds, v1alpha1.ImageBuild{Name: fmt.Sprintf("img%d", i), Context: ".", Prepare: []string{"sh", "-c", "echo prepare >> " + trace}})
	}
	s := &v1alpha1.Sandbox{ObjectMeta: metav1.ObjectMeta{Name: "app"}, Spec: v1alpha1.SandboxSpec{Source: &v1alpha1.ChartSource{Path: src}, Build: builds}}
	got, err := buildImages(context.Background(), &Env{}, Options{Builder: "docker"}, s, &Record{}, "registry.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 5 {
		t.Fatalf("built %v", got)
	}
	b, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Fields(string(b))
	running, most := 0, 0
	for i, l := range lines {
		switch l {
		case "prepare":
			if i >= 5 {
				t.Errorf("a prepare ran after a build started: %v", lines)
			}
		case "start":
			running++
			most = max(most, running)
		case "end":
			running--
		}
	}
	if most < 2 || most > maxBuilds {
		t.Errorf("at most %d builds ran at once, want 2 to %d: %v", most, maxBuilds, lines)
	}
}

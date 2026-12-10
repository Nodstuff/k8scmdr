package sandbox

import (
	"strings"
	"testing"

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
	for in, want := range map[string]string{"tmeaney": "tmeaney", "tom@x.com": "tom_x.com", "-a-": "a"} {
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

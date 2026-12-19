package build

import (
	"context"
	"os"
	"testing"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

// TestLiveBuild builds and pushes real images when K8SCMDR_BUILD_SOURCE and
// K8SCMDR_BUILD_REPO are set.
func TestLiveBuild(t *testing.T) {
	src, repo := os.Getenv("K8SCMDR_BUILD_SOURCE"), os.Getenv("K8SCMDR_BUILD_REPO")
	if src == "" || repo == "" {
		t.Skip("set K8SCMDR_BUILD_SOURCE and K8SCMDR_BUILD_REPO")
	}
	b := &Builder{Source: src, Repo: repo, Log: os.Stderr}
	tag := Tag(context.Background(), src)
	for _, img := range []v1alpha1.ImageBuild{
		{Name: "app", Ko: &v1alpha1.KoBuild{ImportPath: "./cmd/app"}},
		{Name: "app-ui", Prepare: []string{"task", "ui:image:context"}, Context: "docker/app-ui"},
	} {
		if err := b.Prepare(context.Background(), img); err != nil {
			t.Fatal(err)
		}
		got, err := b.Build(context.Background(), img, tag)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("pushed %s %s", got.Ref(), got.Digest)
	}
}

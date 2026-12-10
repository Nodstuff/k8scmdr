package image

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/Nodstuff/k8scmdr/internal/platform"
)

func TestImageIsArm64AndUnprivileged(t *testing.T) {
	img, tag, err := Image([]byte("#!/bin/true\n"))
	if err != nil {
		t.Fatal(err)
	}
	cf, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	if cf.Architecture != "arm64" || cf.OS != "linux" || cf.Config.User != "65532:65532" {
		t.Fatalf("config: %+v", cf)
	}
	if mt, _ := img.MediaType(); mt != "application/vnd.oci.image.manifest.v1+json" {
		t.Fatalf("Zot needs an OCI manifest, got %s", mt)
	}
	if len(tag) != 16 {
		t.Fatalf("tag %q", tag)
	}
	if _, tag2, _ := Image([]byte("other")); tag2 == tag {
		t.Fatal("a different binary must get a different tag")
	}
}

func TestChartRenders(t *testing.T) {
	files, err := fs.Sub(chartFS, "chart")
	if err != nil {
		t.Fatal(err)
	}
	out, err := platform.Render(platform.Component{
		Release: Release, Namespace: platform.Namespace, Files: files,
		Values: map[string]any{"image": "registry.x.y/k8scmdr/reaper:abc", "configMap": platform.ReaperConfigMap, "clusterYAML": "kind: Cluster\n"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"kind: Deployment", "name: " + platform.ReaperConfigMap, "readOnlyRootFilesystem: true", "registry.x.y/k8scmdr/reaper:abc"} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered chart lacks %q", want)
		}
	}
}

package image

import (
	"io/fs"
	"reflect"
	"slices"
	"strings"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/core"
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
	out := render(t, map[string]any{"image": "registry.x.y/k8scmdr/reaper@sha256:abc", "configMap": platform.ReaperConfigMap, "clusterYAML": "kind: Cluster\n"})
	for _, want := range []string{"kind: Deployment", "name: " + platform.ReaperConfigMap, "readOnlyRootFilesystem: true", "registry.x.y/k8scmdr/reaper@sha256:abc"} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered chart lacks %q", want)
		}
	}
}

func render(t *testing.T, values map[string]any) string {
	t.Helper()
	files, err := fs.Sub(chartFS, "chart")
	if err != nil {
		t.Fatal(err)
	}
	out, err := platform.Render(platform.Component{Release: Release, Namespace: platform.Namespace, Files: files, Values: values})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// The reaper may read and delete anything, but write only the ConfigMap
// and NATS objects it keeps; and only in the core when there is one.
func TestChartRBAC(t *testing.T) {
	c := cluster()
	for _, withCore := range []bool{false, true} {
		if !withCore {
			c.Spec.Core = nil
		} else {
			c.Spec.Core = map[string]v1alpha1.ClusterCore{"nats": {}}
		}
		values, err := chartValues(c, v1.Hash{Algorithm: "sha256", Hex: "abc"})
		if err != nil {
			t.Fatal(err)
		}
		var coreRules []rbacv1.PolicyRule
		for _, doc := range strings.Split(render(t, values), "\n---") {
			var obj struct {
				Kind     string            `json:"kind"`
				Metadata metav1.ObjectMeta `json:"metadata"`
				Rules    []rbacv1.PolicyRule
			}
			if err := yaml.Unmarshal([]byte(doc), &obj); err != nil {
				t.Fatal(err)
			}
			switch {
			case obj.Kind == "ClusterRole":
				for _, r := range obj.Rules {
					for _, v := range r.Verbs {
						if !slices.Contains([]string{"get", "list", "watch", "delete", "deletecollection"}, v) {
							t.Errorf("ClusterRole may %s %v", v, r.Resources)
						}
					}
				}
			case obj.Kind == "Role" && obj.Metadata.Namespace == core.Namespace:
				coreRules = obj.Rules
			}
		}
		want := []rbacv1.PolicyRule{
			{APIGroups: []string{""}, Resources: []string{"secrets"}, ResourceNames: []string{core.NATSAccounts}, Verbs: []string{"update"}},
			{APIGroups: []string{""}, Resources: []string{"pods"}, Verbs: []string{"patch"}},
		}
		if !withCore {
			want = nil
		}
		if !reflect.DeepEqual(coreRules, want) {
			t.Errorf("core %v: Role rules %+v, want %+v", withCore, coreRules, want)
		}
	}
}

func cluster() *v1alpha1.Cluster {
	c := &v1alpha1.Cluster{}
	c.Name = "dev"
	c.Spec.DNS.Zone = "sbx.example.com"
	return c
}

// The pod restarts when its record's hash changes, so status and
// annotations that change on every `cluster up` must stay out of it.
func TestChartValues(t *testing.T) {
	digest := v1.Hash{Algorithm: "sha256", Hex: "0123"}
	base, err := chartValues(cluster(), digest)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := base["image"], "registry.dev.sbx.example.com/k8scmdr/reaper@sha256:0123"; got != want {
		t.Errorf("image = %v, want %v", got, want)
	}
	for _, tc := range []struct {
		name   string
		change func(*v1alpha1.Cluster)
		same   bool
	}{
		{"a condition", func(c *v1alpha1.Cluster) {
			c.Status.Conditions = []metav1.Condition{{Type: "Ready", Status: "True", LastTransitionTime: metav1.Now()}}
		}, true},
		{"the phase", func(c *v1alpha1.Cluster) { c.Status.Phase = "Ready" }, true},
		{"an annotation", func(c *v1alpha1.Cluster) {
			c.Annotations = map[string]string{"k8scmdr.dev/api-allowlist": "192.0.2.1/32"}
		}, true},
		{"the hosted zone", func(c *v1alpha1.Cluster) { c.Status.HostedZoneID = "Z0123" }, false},
		{"the spec", func(c *v1alpha1.Cluster) { c.Spec.Owner = "someone@example.com" }, false},
	} {
		c := cluster()
		tc.change(c)
		got, err := chartValues(c, digest)
		if err != nil {
			t.Fatal(err)
		}
		if same := got["clusterYAML"] == base["clusterYAML"]; same != tc.same {
			t.Errorf("%s: record unchanged = %v, want %v:\n%s", tc.name, same, tc.same, got["clusterYAML"])
		}
	}
}

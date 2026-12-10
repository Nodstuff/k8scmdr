package project

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

// clusterPlan is the demo chart with its cluster-wide objects on: a
// ClusterRole demo-reader and a ClusterIssuer demo.
func clusterPlan(t *testing.T, allow ...v1alpha1.ObjectSelector) (*Plan, *Rendered) {
	t.Helper()
	p, err := prepare(t, sandbox(nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	p.Values["clusterWide"] = map[string]any{"enabled": true}
	p.ClusterScoped = allow
	r, err := Render(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	return p, r
}

func reasons(r *Rendered) map[string]string {
	out := map[string]string{}
	for _, pr := range Check(r, "sbx-pr-1", nil) {
		out[pr.Object.Kind] = pr.Reason
	}
	return out
}

func TestCheckClusterScopedAllowlist(t *testing.T) {
	for _, tc := range []struct {
		name    string
		allow   []v1alpha1.ObjectSelector
		flagged []string
	}{
		{"no allowlist refuses both", nil, []string{"ClusterIssuer", "ClusterRole"}},
		{"a kind allows every object of it", []v1alpha1.ObjectSelector{{Kind: "ClusterRole"}}, []string{"ClusterIssuer"}},
		{"an exact name allows that object", []v1alpha1.ObjectSelector{{Kind: "ClusterRole", Name: "demo-reader"}, {Kind: "ClusterIssuer", Name: "demo"}}, nil},
		{"another name does not", []v1alpha1.ObjectSelector{{Kind: "ClusterRole", Name: "other"}}, []string{"ClusterIssuer", "ClusterRole"}},
		{"a glob matches per-sandbox names", []v1alpha1.ObjectSelector{{Kind: "ClusterRole", Name: "demo-*"}}, []string{"ClusterIssuer"}},
		{"a glob does not match other names", []v1alpha1.ObjectSelector{{Kind: "ClusterRole", Name: "x-*"}}, []string{"ClusterIssuer", "ClusterRole"}},
		{"the kind must match too", []v1alpha1.ObjectSelector{{Kind: "ClusterRoleBinding", Name: "demo-reader"}}, []string{"ClusterIssuer", "ClusterRole"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, r := clusterPlan(t, tc.allow...)
			got := reasons(r)
			for _, k := range tc.flagged {
				if !strings.Contains(got[k], "spec.clusterScoped") || !strings.Contains(got[k], "cluster-scoped") {
					t.Errorf("%s: reason = %q, want the old message plus a hint naming spec.clusterScoped", k, got[k])
				}
			}
			for _, k := range []string{"ClusterIssuer", "ClusterRole"} {
				if _, flagged := got[k]; flagged != contains(tc.flagged, k) {
					t.Errorf("%s flagged = %v, want %v (%v)", k, flagged, contains(tc.flagged, k), got)
				}
			}
			// The namespace rule still applies: the allowlist only covers
			// cluster-scoped objects.
			if !strings.Contains(got["ServiceAccount"], "elsewhere") {
				t.Errorf("ServiceAccount in another namespace not flagged: %v", got)
			}
		})
	}
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func TestClusterObjects(t *testing.T) {
	_, r := clusterPlan(t, v1alpha1.ObjectSelector{Kind: "ClusterRole"}, v1alpha1.ObjectSelector{Kind: "ConfigMap"})
	got := r.ClusterObjects(nil)
	// A ConfigMap is namespaced, so listing it allows nothing.
	if len(got) != 1 || got[0].Kind != "ClusterRole" || got[0].Name != "demo-reader" {
		t.Errorf("ClusterObjects = %v", got)
	}
	if got := reasons(r); got["ConfigMap"] != "" {
		t.Errorf("ConfigMap flagged: %v", got)
	}
}

func TestPrepareTakesAllowlistAndLabels(t *testing.T) {
	f, e := demo(t)
	e.Project.Spec.ClusterScoped = []v1alpha1.ObjectSelector{{Kind: "ClusterRole", Name: "demo-*"}}
	s := sandbox(nil, nil)
	d, err := Placeholders(NewData(s.Name, "tom@example.com", "dev", "dev.sbx.example.com"), e, s)
	if err != nil {
		t.Fatal(err)
	}
	p, err := Prepare(context.Background(), f, Input{Sandbox: s, Project: e, Data: d})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.ClusterScoped) != 1 || p.Labels[LabelSandbox] != "pr-1" || p.Labels[LabelOwner] != "tom_example.com" {
		t.Errorf("allowlist %v, labels %v", p.ClusterScoped, p.Labels)
	}
}

func TestClusterScopedObjectsAreLabelled(t *testing.T) {
	p, _ := clusterPlan(t, v1alpha1.ObjectSelector{Kind: "ClusterRole"})
	p.Labels = SandboxLabels("pr-1", "alice")
	// What Helm applies: the ClusterRole carries both labels, nothing else
	// does.
	r2, err := Render(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	docs := strings.Split(r2.Manifest, "\n---\n")
	var role, issuer, cm string
	for _, d := range docs {
		switch {
		case strings.Contains(d, "kind: ClusterRole"):
			role = d
		case strings.Contains(d, "kind: ClusterIssuer"):
			issuer = d
		case strings.Contains(d, "kind: ConfigMap"):
			cm = d
		}
	}
	for _, want := range []string{"k8scmdr.dev/sandbox: pr-1", "k8scmdr.dev/owner: alice"} {
		if !strings.Contains(role, want) {
			t.Errorf("ClusterRole lacks %s:\n%s", want, role)
		}
		if strings.Contains(issuer, want) || strings.Contains(cm, want) {
			t.Errorf("an object that is not allowed carries %s", want)
		}
	}
}

func TestPostRendererChainsDropAndLabels(t *testing.T) {
	p, _ := clusterPlan(t, v1alpha1.ObjectSelector{Kind: "ClusterRole"})
	p.Labels = SandboxLabels("pr-1", "")
	if pr := p.PostRenderer(); pr == nil {
		t.Fatal("no post-renderer with an allowlist and labels")
	}
	p.Drop = []v1alpha1.ObjectSelector{{Kind: "ClusterIssuer"}}
	out, err := p.PostRenderer().Run(bytes.NewBufferString("kind: ClusterIssuer\nmetadata:\n  name: x\n---\nkind: ClusterRole\nmetadata:\n  name: y\n"))
	if err != nil {
		t.Fatal(err)
	}
	s := out.String()
	if strings.Contains(s, "ClusterIssuer") || !strings.Contains(s, "k8scmdr.dev/sandbox: pr-1") || strings.Contains(s, "k8scmdr.dev/owner") {
		t.Errorf("chain output:\n%s", s)
	}
	p.Drop, p.ClusterScoped = nil, nil
	if p.PostRenderer() != nil {
		t.Error("a post-renderer with nothing to do")
	}
}

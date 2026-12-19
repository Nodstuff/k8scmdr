package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/core"
	"github.com/Nodstuff/k8scmdr/internal/project"
	"github.com/Nodstuff/k8scmdr/internal/sandbox"
)

func TestClusterNamesSkipsOtherKubeconfigsOfACluster(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	dir := filepath.Join(cfg, "k8scmdr", "kubeconfig")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"dev.yaml", "dev.vpn.yaml", "dev.as-ci.yaml", "prod.yaml"} {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := clusterNames(); !slices.Equal(got, []string{"dev", "prod"}) {
		t.Fatalf("clusterNames = %v, want [dev prod]", got)
	}
}

func TestRenderWithoutSourceKeepsTheChartsImages(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	cat, err := filepath.Abs("../../internal/project/testdata/catalogue")
	if err != nil {
		t.Fatal(err)
	}
	chart := filepath.Join(filepath.Dir(cat), "chart")
	for _, tc := range []struct {
		source string
		pushed bool
	}{{"", false}, {chart, true}} {
		var out bytes.Buffer
		o := renderOpts{project: "demo", name: "pr-1", catalogues: []string{cat}, source: tc.source, output: "values"}
		if err := runRender(context.Background(), &out, io.Discard, o); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(out.String(), "/pr-1/demo"); got != tc.pushed {
			t.Errorf("source %q: values name a pushed image = %v, want %v:\n%s", tc.source, got, tc.pushed, out.String())
		}
	}
}

func TestUpFromAFileRefusesTheFlagsItWouldIgnore(t *testing.T) {
	for _, o := range []upOpts{
		{renderOpts: renderOpts{source: "."}},
		{renderOpts: renderOpts{addons: []string{"ui"}}},
		{renderOpts: renderOpts{allAddons: true}},
		{renderOpts: renderOpts{core: []string{"postgres=own"}}},
		{renderOpts: renderOpts{name: "other"}},
	} {
		o.file = "does-not-matter.yaml"
		err := runUp(context.Background(), io.Discard, io.Discard, o)
		if err == nil || !strings.Contains(err.Error(), "go") || !strings.Contains(err.Error(), "--project") {
			t.Errorf("%+v: err = %v, want a refusal that points at --project", o.renderOpts, err)
		}
	}
}

func TestDefaultSandboxName(t *testing.T) {
	for _, tc := range []struct{ user, proj, want string }{
		{"alice", "myapp", "alice-myapp"},
		{"Alice.Smith", "api", "alice-smith-api"},
		{"christopher", "billing-api", "christop-billing-api"},
		{"christopher", "billing-worker", "chris-billing-worker"},
		{"", "myapp", "me-myapp"},
	} {
		got := defaultSandboxName(tc.user, tc.proj)
		if got != tc.want {
			t.Errorf("defaultSandboxName(%q, %q) = %q, want %q", tc.user, tc.proj, got, tc.want)
		}
	}
	a := defaultSandboxName("alice", "payments-reconciler")
	b := defaultSandboxName("alice", "payments-reconciliation")
	c := defaultSandboxName("bob", "payments-reconciler")
	if a == b || a == c || len(a) > 20 || !strings.HasPrefix(a, "payments-recon") {
		t.Errorf("long Project names: %q, %q, %q; want distinct names of at most 20 characters", a, b, c)
	}
}

func TestDefaultNameKeepsYourSandboxFromAnOlderVersion(t *testing.T) {
	record := func(name, proj, owner string) *corev1.Secret {
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: sandbox.RecordName, Namespace: project.Namespace(name)},
			Data:       map[string][]byte{"sandbox.yaml": []byte("spec:\n  project: " + proj + "\n  owner: " + owner + "\n")},
		}
	}
	// The cluster calls you asmith; the OS calls you alice.
	for _, tc := range []struct {
		desc string
		objs []runtime.Object
		want string
	}{
		{"nothing yet", nil, "asmith-myapp"},
		{"yours under the old name", []runtime.Object{record("alice-myapp", "myapp", "asmith")}, "alice-myapp"},
		{"another Project under the old name", []runtime.Object{record("alice-myapp", "other", "asmith")}, "asmith-myapp"},
		{"someone else's under the old name", []runtime.Object{record("alice-myapp", "myapp", "bob")}, "asmith-myapp"},
		{"both names", []runtime.Object{record("alice-myapp", "myapp", "asmith"), record("asmith-myapp", "myapp", "asmith")}, "asmith-myapp"},
	} {
		e := &sandbox.Env{Core: &core.Env{Kube: fake.NewSimpleClientset(tc.objs...)}, Log: io.Discard}
		got, err := defaultNameOn(context.Background(), e, "asmith", "alice", "myapp")
		if err != nil || got != tc.want {
			t.Errorf("%s: name = %q, %v; want %q", tc.desc, got, err, tc.want)
		}
	}
}

func TestLsNotesClustersItLeavesOutOrThatAreNotReady(t *testing.T) {
	rec := func(name, phase string) *v1alpha1.Cluster {
		c := &v1alpha1.Cluster{}
		c.Name, c.Status.Phase = name, v1alpha1.ClusterPhase(phase)
		return c
	}
	list, notes := lsNotes([]*v1alpha1.Cluster{rec("dev", "Ready"), rec("stage", "Degraded"), rec("prod", "Ready")}, []string{"dev", "stage", "gone"})
	if !slices.Equal(list, []string{"dev", "stage"}) {
		t.Errorf("list = %q, want the joined clusters that have a record", list)
	}
	if len(notes) != 3 || !strings.HasPrefix(notes[0], "stage is Degraded") || !strings.HasPrefix(notes[1], "prod is not on this machine") || !strings.Contains(notes[1], "vpn join prod --config") || !strings.Contains(notes[2], "kubeconfig/gone.yaml") {
		t.Fatalf("notes = %q", notes)
	}
}

func TestExpiry(t *testing.T) {
	for _, tc := range []struct {
		in   time.Duration
		want string
	}{
		{3 * time.Hour, "in 3h0m"},
		{-12 * time.Minute, "overdue 12m"},
		{-26 * time.Hour, "overdue 26h0m"},
	} {
		if got := expiry(time.Now().Add(tc.in)); got != tc.want {
			t.Errorf("expiry(now%+v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

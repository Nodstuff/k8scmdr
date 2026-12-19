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

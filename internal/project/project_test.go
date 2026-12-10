package project

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

func demo(t *testing.T) (*Fetcher, *Entry) {
	t.Helper()
	cats := []Catalogue{{Ref: "testdata/catalogue", Dir: "testdata/catalogue"}}
	e, err := Find(cats, "demo")
	if err != nil {
		t.Fatal(err)
	}
	return &Fetcher{CacheDir: t.TempDir()}, &e
}

func sandbox(addons []string, core map[string]v1alpha1.CoreBinding) *v1alpha1.Sandbox {
	return &v1alpha1.Sandbox{
		ObjectMeta: metav1.ObjectMeta{Name: "pr-1"},
		Spec: v1alpha1.SandboxSpec{
			Project: "demo", Addons: addons, Core: core,
			Build: []v1alpha1.ImageBuild{{Name: "demo"}},
		},
	}
}

func prepare(t *testing.T, s *v1alpha1.Sandbox) (*Plan, error) {
	t.Helper()
	f, e := demo(t)
	d, err := Placeholders(NewData(s.Name, "me", "dev", "dev.sbx.example.com"), e, s)
	if err != nil {
		t.Fatal(err)
	}
	return Prepare(context.Background(), f, Input{Sandbox: s, Project: e, Data: d})
}

func TestPrepareLayersAndRenders(t *testing.T) {
	p, err := prepare(t, sandbox([]string{"redis"}, nil))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, l := range p.Layers {
		names = append(names, l.Name)
	}
	want := "project file sandbox-values.yaml,always,core postgres (tenant),addon cache,addon redis,images"
	if got := strings.Join(names, ","); got != want {
		t.Errorf("layers = %s\nwant     %s", got, want)
	}
	if p.Release != "demo" || p.Namespace != "sbx-pr-1" {
		t.Errorf("release %s in %s", p.Release, p.Namespace)
	}
	if got := strings.Join(p.Addons, ","); got != "cache,redis" {
		t.Errorf("addons = %s, want cache,redis (requires expanded)", got)
	}
	if p.Secrets["db"]["password"] != "PLACEHOLDER-postgres-password" {
		t.Errorf("secret = %v", p.Secrets)
	}
	if s := p.Secrets["db"]["session"]; len(s) != 52 {
		t.Errorf("random value %q, want 52 characters", s)
	}

	r, err := Render(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`image: "registry.dev.sbx.example.com/pr-1/demo:render"`,
		`url: "PLACEHOLDER-postgres-url"`,
		`host: "pr-1-app.dev.sbx.example.com"`,
		`redis: "true"`,
	} {
		if !strings.Contains(r.Manifest, want) {
			t.Errorf("manifest lacks %s:\n%s", want, r.Manifest)
		}
	}
	// The project's values file turned the cluster-wide objects off; only
	// the ServiceAccount aimed at another namespace is left.
	probs := Check(r, p.Namespace, nil)
	if len(probs) != 1 || probs[0].Object.Kind != "ServiceAccount" || !strings.Contains(probs[0].Reason, "elsewhere") {
		t.Errorf("problems = %v", probs)
	}
}

func TestOwnModeAndClusterScoped(t *testing.T) {
	s := sandbox(nil, map[string]v1alpha1.CoreBinding{"postgres": {Mode: v1alpha1.CoreModeOwn}})
	p, err := prepare(t, s)
	if err != nil {
		t.Fatal(err)
	}
	if p.Values["url"] != "own" || len(p.Secrets) != 0 {
		t.Errorf("own mode: url=%v secrets=%v", p.Values["url"], p.Secrets)
	}

	// Turn the cluster-wide objects back on and drop one of them.
	p.Values["clusterWide"] = map[string]any{"enabled": true}
	p.Drop = []v1alpha1.ObjectSelector{{Kind: "ClusterIssuer"}, {Kind: "Ingress", Name: "gone"}}
	r, err := Render(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Dropped) != 1 || r.Dropped[0].Kind != "ClusterIssuer" {
		t.Errorf("dropped = %v", r.Dropped)
	}
	kinds := map[string]string{}
	for _, pr := range Check(r, p.Namespace, nil) {
		kinds[pr.Object.Kind] = pr.Reason
	}
	if !strings.Contains(kinds["ClusterRole"], "cluster-scoped") {
		t.Errorf("ClusterRole not flagged: %v", kinds)
	}
	if !strings.Contains(kinds["Ingress"], "matched nothing") {
		t.Errorf("unused drop rule not flagged: %v", kinds)
	}
	if _, ok := kinds["ClusterIssuer"]; ok {
		t.Errorf("dropped ClusterIssuer still flagged")
	}
}

func TestPrepareErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		s    *v1alpha1.Sandbox
		want string
	}{
		"unknown addon":  {sandbox([]string{"nope"}, nil), `unknown add-on "nope"`},
		"missing toggle": {sandbox([]string{"typo"}, nil), "the chart has no boolean nosuch.enabled"},
		"unknown core":   {sandbox(nil, map[string]v1alpha1.CoreBinding{"nats": {}}), "does not use nats"},
		"no main wiring": {sandbox(nil, map[string]v1alpha1.CoreBinding{"postgres": {Mode: v1alpha1.CoreModeMain}}), "no main wiring for core.postgres"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := prepare(t, tc.s)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestRenderStrings(t *testing.T) {
	d := NewData("a", "", "dev", "dev.z")
	d.Tenant = map[string]map[string]string{"nats": {"url": "nats://u:p@h"}}
	v, err := renderStrings(map[string]any{
		"list": []any{`{{ .Host "" }}`, 3},
		"same": []any{`{{ random "x" }}`, `{{ random "x" }}`},
		"pw":   `{{ .Tenant.nats.url }}`,
	}, d)
	if err != nil {
		t.Fatal(err)
	}
	m := v.(map[string]any)
	if m["list"].([]any)[0] != "a.dev.z" || m["pw"] != "nats://u:p@h" {
		t.Errorf("got %v", m)
	}
	if same := m["same"].([]any); same[0] != same[1] {
		t.Errorf("random not stable: %v", same)
	}
	if _, err := renderStrings(map[string]any{"x": "{{ .Tenant.nats.password }}"}, d); err == nil {
		t.Error("a missing tenant key rendered without error")
	}
}

func TestStaticScope(t *testing.T) {
	for kind, namespaced := range map[string]bool{
		"Deployment": true, "ClusterRole": false, "ClusterSecretStore": false,
		"ClickHouseInstallation": true, "StorageClass": false, "HTTPRoute": true,
	} {
		if got, _ := StaticScope("", kind); got != namespaced {
			t.Errorf("%s namespaced = %v", kind, got)
		}
	}
}

func TestNeedsLetsProvidersReadOptions(t *testing.T) {
	e := &Entry{Project: &v1alpha1.Project{}}
	e.Project.Name = "app"
	e.Project.Spec.Core = map[string]v1alpha1.ProjectCore{
		"db":   {Provider: "postgres", Options: &apiextensionsv1.JSON{Raw: []byte(`{"extensions":["vector"]}`)}, Tenant: &v1alpha1.Wiring{}},
		"auth": {Provider: "dex", Options: &apiextensionsv1.JSON{Raw: []byte(`{"public":true,"redirectURIs":["https://{{ .Host \"app\" }}/cb"]}`)}, Tenant: &v1alpha1.Wiring{}},
		"bus":  {Provider: "nats", Tenant: &v1alpha1.Wiring{}, Own: &v1alpha1.Wiring{}},
	}
	s := &v1alpha1.Sandbox{}
	s.Name = "s1"
	s.Spec.Core = map[string]v1alpha1.CoreBinding{"bus": {Mode: v1alpha1.CoreModeOwn}}
	n, err := Needs(e, s, NewData("s1", "me", "dev", "dev.sbx.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	tn := n.Tenant
	if !tn.Public || len(tn.Extensions) != 1 || tn.RedirectURIs[0] != "https://s1-app.dev.sbx.example.com/cb" {
		t.Fatalf("tenant %+v", tn)
	}
	if strings.Join(tn.Providers, ",") != "dex,postgres" {
		t.Fatalf("providers %v: nats is in own mode and needs no tenant", tn.Providers)
	}
	e.Project.Spec.Core["db"] = v1alpha1.ProjectCore{Provider: "postgres", Options: &apiextensionsv1.JSON{Raw: []byte(`{"extensoins":["vector"]}`)}, Tenant: &v1alpha1.Wiring{}}
	if _, err := Needs(e, s, NewData("s1", "me", "dev", "dev.sbx.example.com")); err == nil || !strings.Contains(err.Error(), "extensoins") {
		t.Fatalf("a misspelt option should be rejected, got %v", err)
	}
}

func TestHostnames(t *testing.T) {
	r := &Rendered{Manifest: `---
# Source: app/templates/route.yaml
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata: {name: web}
spec:
  hostnames: [b.dev.sbx.example.com, a.dev.sbx.example.com]
---
apiVersion: gateway.networking.k8s.io/v1
kind: GRPCRoute
metadata: {name: api}
spec:
  hostnames: [a.dev.sbx.example.com]
---
apiVersion: v1
kind: Service
metadata: {name: web}
spec:
  hostnames: [not-a-route.example.com]
`}
	got, err := Hostnames(r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "a.dev.sbx.example.com,b.dev.sbx.example.com" {
		t.Fatalf("Hostnames = %v", got)
	}
}

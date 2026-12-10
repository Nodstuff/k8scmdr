package project

import (
	"strings"
	"testing"
)

// A chart that renders a kind the cluster does not serve is told which
// spec field installs its operator, when k8scmdr has one.
func TestCheckNamesTheOperatorFieldForUnservedKinds(t *testing.T) {
	scope := func(string, string) (bool, bool) { return false, false }
	r := &Rendered{Objects: []Object{
		{APIVersion: "postgresql.cnpg.io/v1", Kind: "Cluster", Name: "pg", Source: "templates/pg.yaml"},
		{APIVersion: "external-secrets.io/v1", Kind: "ExternalSecret", Name: "db", Source: "templates/es.yaml"},
		{APIVersion: "clickhouse.example.com/v1", Kind: "ClickHouseInstallation", Name: "ch", Source: "templates/ch.yaml"},
	}}
	got := map[string]string{}
	for _, p := range Check(r, "sbx-a", scope) {
		got[p.Object.Kind] = p.String()
	}
	for kind, want := range map[string]string{
		"Cluster":        "set spec.operators.cloudnativePG on the cluster and run `k8scmdr cluster up`",
		"ExternalSecret": "set spec.operators.externalSecrets on the cluster and run `k8scmdr cluster up`",
	} {
		if !strings.Contains(got[kind], "the cluster does not serve") || !strings.Contains(got[kind], want) {
			t.Errorf("%s: %q does not say %q", kind, got[kind], want)
		}
	}
	if s := got["ClickHouseInstallation"]; !strings.Contains(s, "its operator or CRD is missing") || strings.Contains(s, "spec.operators") {
		t.Errorf("a kind k8scmdr has no operator for: %q", s)
	}
}

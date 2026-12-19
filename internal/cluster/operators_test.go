package cluster

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

func TestVarsExternalSecretsRole(t *testing.T) {
	c := eksCluster()
	if Vars(c)["external_secrets"] != false {
		t.Errorf("external_secrets = %v without operators, want false", Vars(c)["external_secrets"])
	}
	c.Spec.Operators = &v1alpha1.OperatorsSpec{CloudNativePG: &v1alpha1.OperatorSpec{}}
	if Vars(c)["external_secrets"] != false {
		t.Error("CloudNativePG alone must not create the external-secrets role")
	}
	c.Spec.Operators.ExternalSecrets = &v1alpha1.ExternalSecretsSpec{}
	if Vars(c)["external_secrets"] != true {
		t.Error("externalSecrets: {} must create the role")
	}
}

type guardPlatform struct {
	fakePlatform
	checked []string
	err     error
}

func (g *guardPlatform) CheckRemovals(_ context.Context, _, _ *v1alpha1.Cluster, kc string) error {
	g.checked = append(g.checked, filepath.Base(kc))
	return g.err
}

func TestRemovesCore(t *testing.T) {
	c := func(core map[string]v1alpha1.ClusterCore) *v1alpha1.Cluster {
		x := eksCluster()
		x.Spec.Core = core
		return x
	}
	pg, auth := map[string]v1alpha1.ClusterCore{"postgres": {}}, map[string]v1alpha1.ClusterCore{"auth": {Provider: "dex"}, "postgres": {}}
	for _, tc := range []struct {
		prev, next map[string]v1alpha1.ClusterCore
		want       bool
	}{
		{nil, pg, false},
		{pg, auth, false},
		{auth, pg, true},
		{auth, map[string]v1alpha1.ClusterCore{"dex": {}, "db": {Provider: "postgres"}}, false},
		{pg, nil, true},
	} {
		if got := removesCore(c(tc.prev), c(tc.next)); got != tc.want {
			t.Errorf("%v → %v: removesCore = %v, want %v", tc.prev, tc.next, got, tc.want)
		}
	}
}

// Turning an operator off is checked against the cluster before Terraform
// removes anything, such as external-secrets' IAM role.
func TestUpChecksOperatorRemovalBeforeTerraform(t *testing.T) {
	ctx := context.Background()
	m, run, _ := newManager(t, "203.0.113.7")
	g := &guardPlatform{}
	m.Platform = g
	with := eksCluster()
	with.Spec.Operators = &v1alpha1.OperatorsSpec{ExternalSecrets: &v1alpha1.ExternalSecretsSpec{}}
	if _, err := m.Up(ctx, with); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Up(ctx, with); err != nil {
		t.Fatal(err)
	}
	if len(g.checked) != 0 {
		t.Fatalf("checked %v when nothing was removed", g.checked)
	}
	applies := len(run.applied)

	g.err = errors.New("operator still in use")
	if _, err := m.Up(ctx, eksCluster()); err == nil || !strings.Contains(err.Error(), "still in use") {
		t.Fatalf("err = %v", err)
	}
	if len(run.applied) != applies {
		t.Fatal("terraform ran although the operator is in use")
	}
	g.err = nil
	if _, err := m.Up(ctx, eksCluster()); err != nil {
		t.Fatal(err)
	}
	last := run.applied[len(run.applied)-1]
	if len(g.checked) != 2 || last["external_secrets"] != false {
		t.Fatalf("checked %v; vars %v", g.checked, last)
	}
}

func TestVarsPodIdentities(t *testing.T) {
	c := eksCluster()
	if got := Vars(c)["pod_identities"].([]map[string]any); len(got) != 0 {
		t.Fatalf("pod_identities = %v without the field, want an empty list", got)
	}
	c.Spec.EKS.PodIdentities = []v1alpha1.PodIdentity{{
		Name: "data", Namespace: "app", ServiceAccount: "reader",
		S3: v1alpha1.PodIdentityS3{Read: []string{"b1"}},
	}}
	got := Vars(c)["pod_identities"].([]map[string]any)
	want := map[string]any{"name": "data", "namespace": "app", "service_account": "reader", "s3_read": []string{"b1"}, "s3_read_write": []string{}}
	if len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Fatalf("pod_identities = %v, want [%v]", got, want)
	}
}

// Absent must reach Terraform as 0, which leaves existing groups' launch
// templates, and so their nodes, alone.
func TestVarsDiskSize(t *testing.T) {
	c := eksCluster()
	c.Spec.EKS.NodeGroups = []v1alpha1.NodeGroup{{Name: "a"}, {Name: "b", DiskSize: 100}}
	groups := Vars(c)["node_groups"].([]map[string]any)
	if groups[0]["disk_size"] != int32(0) || groups[1]["disk_size"] != int32(100) {
		t.Fatalf("disk_size = %v and %v, want 0 and 100", groups[0]["disk_size"], groups[1]["disk_size"])
	}
}

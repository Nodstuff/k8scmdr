package cluster

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/infra"
	"github.com/Nodstuff/k8scmdr/internal/state"
)

type fakeRunner struct {
	applied, destroyed []map[string]any
	backends           []infra.Backend
	applyErr           error
	destroyErr         error
	// out is added to the outputs every apply returns.
	out map[string]string
	// attrs is the state Attribute reads, by address then attribute.
	attrs map[string]map[string]string
}

func (f *fakeRunner) Attribute(_ context.Context, _ map[string]any, address, attribute string) (string, error) {
	return f.attrs[address][attribute], nil
}

func (f *fakeRunner) Apply(_ context.Context, vars map[string]any) (map[string]string, error) {
	f.applied = append(f.applied, vars)
	if f.applyErr != nil {
		return nil, f.applyErr
	}
	out := map[string]string{"cluster_endpoint": "https://abc.eks.amazonaws.com", "cluster_ca": "Q0E="}
	maps.Copy(out, f.out)
	return out, nil
}

func (f *fakeRunner) Destroy(_ context.Context, vars map[string]any) error {
	f.destroyed = append(f.destroyed, vars)
	return f.destroyErr
}

func newManager(t *testing.T, ip string) (*Manager, *fakeRunner, *state.Memory) {
	t.Helper()
	run := &fakeRunner{}
	store := state.NewMemory()
	m := &Manager{
		Store: store,
		NewRunner: func(_ string, b infra.Backend) infra.Runner {
			run.backends = append(run.backends, b)
			return run
		},
		Caller:        func(context.Context) (Identity, error) { return Identity{Account: "123456789012", User: "tom"}, nil },
		PublicIP:      func(context.Context) (string, error) { return ip, nil },
		StateBucket:   "k8scmdr-state",
		StateRegion:   "us-west-2",
		KubeconfigDir: t.TempDir(),
		Now:           func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) },
		ListSandboxes: func(context.Context, string) ([]string, error) { return nil, nil },
		Version:       "0.2.0",
	}
	return m, run, store
}

func eksCluster() *v1alpha1.Cluster {
	c := &v1alpha1.Cluster{}
	c.Name = "dev"
	c.Spec = v1alpha1.ClusterSpec{
		Provider: v1alpha1.ClusterProviderEKS,
		AWS:      &v1alpha1.AWSSpec{AccountID: "123456789012", Region: "us-west-2"},
		EKS: &v1alpha1.EKSSpec{
			Version:    "1.35",
			Network:    &v1alpha1.NetworkSpec{Create: true, CIDR: "10.70.0.0/16"},
			NodeGroups: []v1alpha1.NodeGroup{{Name: "general", InstanceTypes: []string{"m8g.xlarge"}, Min: 1, Max: 3}},
		},
		DNS: v1alpha1.DNSSpec{Zone: "sbx.example.com"},
	}
	return c
}

// The admin role and add-on versions an apply settles are passed back to
// every later apply, whoever runs it; a Kubernetes version change lets the
// add-ons move again.
func TestUpKeepsAdminRoleAndAddonVersions(t *testing.T) {
	ctx := context.Background()
	m, run, store := newManager(t, "203.0.113.7")
	const admin = "arn:aws:iam::123456789012:role/first"
	run.out = map[string]string{
		"admin_role":     admin,
		"addon_versions": `{"coredns":"v1.2.0-eksbuild.1","kube-proxy":"v1.35.0-eksbuild.2"}`,
	}
	if _, err := m.Up(ctx, eksCluster()); err != nil {
		t.Fatal(err)
	}
	if v := run.applied[0]; v["admin_role"] != "" || len(v["addon_versions"].(map[string]string)) != 0 {
		t.Fatalf("first apply: admin_role %v, addon_versions %v; want both empty", v["admin_role"], v["addon_versions"])
	}

	// Another role runs the next applies; its outputs would name itself.
	run.out = map[string]string{"admin_role": "arn:aws:iam::123456789012:role/second"}
	if _, err := m.Up(ctx, eksCluster()); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"coredns": "v1.2.0-eksbuild.1", "kube-proxy": "v1.35.0-eksbuild.2"}
	if v := run.applied[1]; v["admin_role"] != admin || !maps.Equal(v["addon_versions"].(map[string]string), want) {
		t.Fatalf("second apply: admin_role %v, addon_versions %v; want %s, %v", v["admin_role"], v["addon_versions"], admin, want)
	}

	next := eksCluster()
	next.Spec.EKS.Version = "1.36"
	if _, err := m.Up(ctx, next); err != nil {
		t.Fatal(err)
	}
	if v := run.applied[2]; v["admin_role"] != admin || len(v["addon_versions"].(map[string]string)) != 0 {
		t.Fatalf("version change: admin_role %v, addon_versions %v; want %s and none", v["admin_role"], v["addon_versions"], admin)
	}
	rec, err := store.Get(ctx, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Annotations[AnnotationAdminRole] != admin {
		t.Errorf("recorded admin role = %q, want %q", rec.Annotations[AnnotationAdminRole], admin)
	}
}

// A cluster whose record names no admin role keeps the one its access entry
// already has, even when the apply fails, rather than passing to the caller.
func TestUpPinsAdminRoleFromState(t *testing.T) {
	for _, recorded := range []bool{false, true} {
		ctx := context.Background()
		m, run, store := newManager(t, "203.0.113.7")
		if recorded { // made by a k8scmdr that did not record the role
			if err := store.Put(ctx, eksCluster()); err != nil {
				t.Fatal(err)
			}
		}
		const creator = "arn:aws:iam::123456789012:role/creator"
		run.attrs = map[string]map[string]string{adminEntry: {"principal_arn": creator}}
		run.applyErr = errors.New("boom")
		if _, err := m.Up(ctx, eksCluster()); err == nil {
			t.Fatal("want the apply's error")
		}
		if v := run.applied[0]["admin_role"]; v != creator {
			t.Errorf("recorded %v: apply admin_role = %v, want %s", recorded, v, creator)
		}
		rec, err := store.Get(ctx, "dev")
		if err != nil {
			t.Fatal(err)
		}
		if rec.Annotations[AnnotationAdminRole] != creator {
			t.Errorf("recorded %v: admin role = %q, want %q", recorded, rec.Annotations[AnnotationAdminRole], creator)
		}
	}
}

func TestUpRecordsAndApplies(t *testing.T) {
	ctx := context.Background()
	m, run, store := newManager(t, "203.0.113.7")

	got, err := m.Up(ctx, eksCluster())
	if err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase != "Ready" || got.Status.APIServer != "https://abc.eks.amazonaws.com" {
		t.Fatalf("status: %+v", got.Status)
	}
	if got.Spec.Owner != "tom" {
		t.Errorf("owner: want caller default, got %q", got.Spec.Owner)
	}

	b := run.backends[0]
	if b.Bucket != "k8scmdr-state" || b.Key != "clusters/dev/terraform.tfstate" || b.Region != "us-west-2" {
		t.Errorf("backend: %+v", b)
	}
	v := run.applied[0]
	if v["registry_host"] != "registry.dev.sbx.example.com" || v["domain"] != "dev.sbx.example.com" || v["vpc_cidr"] != "10.70.0.0/16" {
		t.Errorf("vars: %+v", v)
	}
	if allow := v["endpoint_public_access_cidrs"].([]string); len(allow) != 1 || allow[0] != "203.0.113.7/32" {
		t.Errorf("allowlist: %v", allow)
	}

	rec, err := store.Get(ctx, "dev")
	if err != nil || rec.Status.Phase != "Ready" {
		t.Fatalf("stored record: %+v, %v", rec, err)
	}
	kc, err := os.ReadFile(filepath.Join(m.KubeconfigDir, "dev.yaml"))
	if err != nil || !strings.Contains(string(kc), "get-token") {
		t.Fatalf("kubeconfig: %s, %v", kc, err)
	}
	if !strings.Contains(string(kc), "- k8scmdr-dev\n") {
		t.Errorf("kubeconfig must ask for a token for the EKS name k8scmdr-dev:\n%s", kc)
	}
}

// The allowlist is replaced on each up, so it stays within EKS's limit and
// stops admitting addresses that ran `cluster up` before.
func TestUpAgainReplacesAllowlistAndKeepsCreation(t *testing.T) {
	ctx := context.Background()
	m, run, store := newManager(t, "203.0.113.7")
	first, err := m.Up(ctx, eksCluster())
	if err != nil {
		t.Fatal(err)
	}
	m.PublicIP = func(context.Context) (string, error) { return "198.51.100.9", nil }
	m.Now = func() time.Time { return time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC) }
	declared := eksCluster()
	declared.Annotations = map[string]string{AnnotationAPIAllowlist: "192.0.2.0/24, 198.51.100.9/32"}
	second, err := m.Up(ctx, declared)
	if err != nil {
		t.Fatal(err)
	}
	if allow := run.applied[1]["endpoint_public_access_cidrs"].([]string); !slices.Equal(allow, []string{"192.0.2.0/24", "198.51.100.9/32"}) {
		t.Errorf("allowlist = %v, want the declared CIDRs and the caller, and not the first caller", allow)
	}
	if !second.CreationTimestamp.Equal(&first.CreationTimestamp) {
		t.Errorf("creation time changed on re-apply")
	}
	if _, err := m.Up(ctx, eksCluster()); err != nil {
		t.Fatal(err)
	}
	if rec, _ := store.Get(ctx, "dev"); rec.Annotations[AnnotationAPIAllowlist] != "198.51.100.9/32" {
		t.Errorf("recorded allowlist = %q, want only the caller once the file declares none", rec.Annotations[AnnotationAPIAllowlist])
	}
}

func TestAPIAllowlist(t *testing.T) {
	many := make([]string, maxAPIAllowlist)
	for i := range many {
		many[i] = fmt.Sprintf("10.0.%d.0/24", i)
	}
	for _, tc := range []struct{ declared, want, wantErr string }{
		{"", "203.0.113.7/32", ""},
		{"203.0.113.7/32", "203.0.113.7/32", ""},
		{"10.0.0.0/8,", "10.0.0.0/8,203.0.113.7/32", ""},
		{"10.0.0.1/8", "", "not an IPv4 CIDR"},
		{"2001:db8::/32", "", "not an IPv4 CIDR"},
		{strings.Join(many, ","), "", "EKS allows 40"},
		{strings.Join(many[:39], ","), strings.Join(many[:39], ",") + ",203.0.113.7/32", ""},
	} {
		got, err := apiAllowlist(tc.declared, "203.0.113.7")
		if got != tc.want || (tc.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
			t.Errorf("apiAllowlist(%.30q) = %q, %v; want %q, %q", tc.declared, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestUpRefusesRegionChange(t *testing.T) {
	ctx := context.Background()
	m, _, _ := newManager(t, "203.0.113.7")
	if _, err := m.Up(ctx, eksCluster()); err != nil {
		t.Fatal(err)
	}
	moved := eksCluster()
	moved.Spec.AWS.Region = "eu-west-1"
	if _, err := m.Up(ctx, moved); err == nil || !strings.Contains(err.Error(), "region cannot change") {
		t.Fatalf("want a region-change error, got %v", err)
	}
}

func TestUpFailureLeavesDegradedRecord(t *testing.T) {
	ctx := context.Background()
	m, run, store := newManager(t, "203.0.113.7")
	run.applyErr = errors.New("boom")
	if _, err := m.Up(ctx, eksCluster()); err == nil {
		t.Fatal("want an error")
	}
	rec, err := store.Get(ctx, "dev")
	if err != nil || rec.Status.Phase != "Degraded" {
		t.Fatalf("a failed apply must leave a Degraded record for `cluster down`: %+v, %v", rec, err)
	}
}

// A failed apply leaves the spec Terraform last applied in the record, so
// bootstrap, down and the removal guards act on what the cluster is.
func TestUpFailureKeepsTheAppliedSpec(t *testing.T) {
	ctx := context.Background()
	m, run, store := newManager(t, "203.0.113.7")
	if _, err := m.Up(ctx, eksCluster()); err != nil {
		t.Fatal(err)
	}
	next := eksCluster()
	next.Spec.EKS.NodeGroups[0].Max = 9
	run.applyErr = errors.New("boom")
	if _, err := m.Up(ctx, next); err == nil {
		t.Fatal("want an error")
	}
	rec, _ := store.Get(ctx, "dev")
	if rec.Spec.EKS.NodeGroups[0].Max != 3 || rec.Status.Phase != "Degraded" || rec.Status.Conditions[0].Reason != "ApplyFailed" {
		t.Fatalf("record: max %d, %s %+v; want the applied max 3, Degraded by ApplyFailed", rec.Spec.EKS.NodeGroups[0].Max, rec.Status.Phase, rec.Status.Conditions)
	}
	run.applyErr = nil
	if _, err := m.Up(ctx, next); err != nil {
		t.Fatal(err)
	}
	if rec, _ := store.Get(ctx, "dev"); rec.Spec.EKS.NodeGroups[0].Max != 9 {
		t.Fatalf("max = %d after a good apply, want 9", rec.Spec.EKS.NodeGroups[0].Max)
	}
}

// Every failure after Terraform has applied leaves Degraded with its
// cause, and keeps the API address so another machine can still reach it.
func TestUpFailureAfterApplyIsDegraded(t *testing.T) {
	ctx := context.Background()
	m, _, store := newManager(t, "203.0.113.7")
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	m.KubeconfigDir = file
	if _, err := m.Up(ctx, eksCluster()); err == nil {
		t.Fatal("want an error")
	}
	rec, _ := store.Get(ctx, "dev")
	if rec.Status.Phase != "Degraded" || rec.Status.Conditions[0].Reason != "KubeconfigFailed" || rec.Status.APIServer == "" {
		t.Fatalf("record: %s %+v, API %q", rec.Status.Phase, rec.Status.Conditions, rec.Status.APIServer)
	}
}

// A run whose record another run wrote in the meantime stops rather than
// overwrite it.
func TestUpStopsWhenTheRecordChanged(t *testing.T) {
	ctx := context.Background()
	m, run, store := newManager(t, "203.0.113.7")
	if _, err := m.Up(ctx, eksCluster()); err != nil {
		t.Fatal(err)
	}
	applies := len(run.applied)
	m.Preflight = func(ctx context.Context, _ *v1alpha1.Cluster) error {
		other, _ := store.Get(ctx, "dev")
		return store.Put(ctx, other)
	}
	if _, err := m.Up(ctx, eksCluster()); !errors.Is(err, state.ErrConflict) {
		t.Fatalf("err = %v, want ErrConflict", err)
	}
	if len(run.applied) != applies {
		t.Fatal("terraform ran on a record another run had changed")
	}
}

func TestUpStampsAndChecksTheVersion(t *testing.T) {
	ctx := context.Background()
	m, run, store := newManager(t, "203.0.113.7")
	if _, err := m.Up(ctx, eksCluster()); err != nil {
		t.Fatal(err)
	}
	if rec, _ := store.Get(ctx, "dev"); rec.Annotations[state.AnnotationWrittenBy] != "v0.2.0" {
		t.Fatalf("written-by = %q", rec.Annotations[state.AnnotationWrittenBy])
	}
	applies := len(run.applied)
	m.Version = "0.1.9"
	for name, f := range map[string]func() error{
		"up":        func() error { _, err := m.Up(ctx, eksCluster()); return err },
		"bootstrap": func() error { _, err := m.Bootstrap(ctx, "dev"); return err },
		"down":      func() error { return m.Down(ctx, "dev", true) },
	} {
		if err := f(); err == nil || !strings.Contains(err.Error(), "upgrade k8scmdr to v0.2.0") {
			t.Errorf("%s by an older k8scmdr: err = %v", name, err)
		}
	}
	rec, _ := store.Get(ctx, "dev")
	if err := m.put(ctx, rec); err == nil { // any other write, such as fail's
		t.Error("an older k8scmdr wrote the record")
	}
	if len(run.applied) != applies || len(run.destroyed) != 0 {
		t.Fatal("an older k8scmdr changed the cluster")
	}
}

func TestPutStampsOnlyReleases(t *testing.T) {
	const pseudo = "v0.1.10-0.20261219120000-abcdef123456"
	for _, tc := range []struct{ running, stamp, want string }{
		{"0.2.0", "", "v0.2.0"},
		{"0.2.0", "v0.1.9", "v0.2.0"},
		{pseudo, "", ""},
		{pseudo, "v0.1.9", "v0.1.9"},
		{pseudo + "+dirty", "v0.1.9", "v0.1.9"},
		{"v0.1.9+dirty", "v0.1.9", "v0.1.9"},
		{"dev", "", ""},
	} {
		m, _, store := newManager(t, "203.0.113.7")
		m.Version = tc.running
		c := eksCluster()
		if tc.stamp != "" {
			c.Annotations = map[string]string{state.AnnotationWrittenBy: tc.stamp}
		}
		if err := m.put(context.Background(), c); err != nil {
			t.Fatalf("%s over %q: %v", tc.running, tc.stamp, err)
		}
		rec, _ := store.Get(context.Background(), "dev")
		if got := rec.Annotations[state.AnnotationWrittenBy]; got != tc.want {
			t.Errorf("%s over %q: stamp = %q, want %q", tc.running, tc.stamp, got, tc.want)
		}
	}
}

func TestCheckVersion(t *testing.T) {
	for _, tc := range []struct{ wrote, running, wantErr string }{
		{"", "dev", ""},
		{"v0.1.9", "0.1.9", ""},
		{"v0.1.9", "0.2.0", ""},
		{"v0.1.10-0.20261219120000-abcdef123456", "0.1.10", ""},
		{"v0.1.9", "v0.1.10-0.20261219120000-abcdef123456", ""},
		{"v0.1.9", "v0.1.9+dirty", ""},
		{"v0.1.10", "v0.1.10-0.20261219120000-abcdef123456+dirty", "upgrade k8scmdr to v0.1.10"},
		{"v0.2.0", "0.1.9", "upgrade k8scmdr to v0.2.0"},
		{"v0.1.10-0.20261219120000-abcdef123456+dirty", "0.1.9", "development build"},
		{"v0.1.10-0.20261219120000-abcdef123456", "0.1.9", "development build"},
		{"v0.2.0", "dev", "has no version"},
	} {
		c := eksCluster()
		c.Annotations = map[string]string{state.AnnotationWrittenBy: tc.wrote}
		err := CheckVersion(c, tc.running)
		if (tc.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
			t.Errorf("record %q, running %q: err = %v, want %q", tc.wrote, tc.running, err, tc.wantErr)
		}
	}
}

func TestUpRefusesTheStateBucketInPodIdentities(t *testing.T) {
	m, run, _ := newManager(t, "203.0.113.7")
	c := eksCluster()
	c.Spec.EKS.PodIdentities = []v1alpha1.PodIdentity{{Name: "data", Namespace: "app", ServiceAccount: "sa", S3: v1alpha1.PodIdentityS3{Read: []string{"assets"}, ReadWrite: []string{"k8scmdr-state"}}}}
	if _, err := m.Up(context.Background(), c); err == nil || !strings.Contains(err.Error(), "k8scmdr-state is k8scmdr's state bucket") {
		t.Fatalf("err = %v", err)
	}
	if len(run.applied) != 0 {
		t.Fatal("applied")
	}
}

func TestUpRefusesAVPNNetworkInTheVPC(t *testing.T) {
	m, run, store := newManager(t, "203.0.113.7")
	c := eksCluster()
	c.Spec.VPN = &v1alpha1.VPNSpec{ClientCIDR: "10.70.200.0/24"}
	if _, err := m.Up(context.Background(), c); err == nil || !strings.Contains(err.Error(), "overlaps the VPC") {
		t.Fatalf("want an overlap error, got %v", err)
	}
	if len(run.applied) != 0 {
		t.Error("terraform ran")
	}
	if _, err := store.Get(context.Background(), "dev"); err == nil {
		t.Error("recorded a cluster it refused")
	}
}

func TestUpRejectsUnsupportedProviders(t *testing.T) {
	m, _, _ := newManager(t, "203.0.113.7")
	c := eksCluster()
	c.Spec.Provider = "k3s"
	if _, err := m.Up(context.Background(), c); err == nil || !strings.Contains(err.Error(), "not supported yet") {
		t.Fatalf("want not-supported error, got %v", err)
	}
}

func TestDownDestroysAndForgets(t *testing.T) {
	ctx := context.Background()
	m, run, store := newManager(t, "203.0.113.7")
	if _, err := m.Up(ctx, eksCluster()); err != nil {
		t.Fatal(err)
	}
	if err := m.Down(ctx, "dev", false); err != nil {
		t.Fatal(err)
	}
	if len(run.destroyed) != 1 || run.destroyed[0]["name"] != "dev" {
		t.Fatalf("destroy vars: %+v", run.destroyed)
	}
	if _, err := store.Get(ctx, "dev"); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("record should be gone, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(m.KubeconfigDir, "dev.yaml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("kubeconfig should be gone, got %v", err)
	}
}

func TestDownFailureKeepsRecord(t *testing.T) {
	ctx := context.Background()
	m, run, store := newManager(t, "203.0.113.7")
	if _, err := m.Up(ctx, eksCluster()); err != nil {
		t.Fatal(err)
	}
	run.destroyErr = errors.New("dependency violation")
	if err := m.Down(ctx, "dev", false); err == nil {
		t.Fatal("want an error")
	}
	rec, err := store.Get(ctx, "dev")
	if err != nil || rec.Status.Phase != "Degraded" {
		t.Fatalf("a failed destroy must keep the record so it can be retried: %+v, %v", rec, err)
	}
}

func TestDownRefusesWithSandboxes(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		list    func(context.Context, string) ([]string, error)
		wantErr string
	}{
		{"sandboxes remain", func(context.Context, string) ([]string, error) { return []string{"alice-app", "bob-app"}, nil }, "2 remain (alice-app, bob-app)"},
		{"cannot count them", func(context.Context, string) ([]string, error) { return nil, errors.New("timeout") }, "counting the cluster's sandboxes: timeout"},
		{"no way to count them", nil, "cannot count"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, run, store := newManager(t, "203.0.113.7")
			if _, err := m.Up(ctx, eksCluster()); err != nil {
				t.Fatal(err)
			}
			m.ListSandboxes = tc.list
			if err := m.Down(ctx, "dev", false); err == nil || !strings.Contains(err.Error(), tc.wantErr) || !strings.Contains(err.Error(), "--force") {
				t.Fatalf("err = %v, want %q and how to override", err, tc.wantErr)
			}
			if rec, _ := store.Get(ctx, "dev"); len(run.destroyed) != 0 || rec.Status.Phase != "Ready" {
				t.Fatalf("destroys = %d, phase = %s; want nothing touched", len(run.destroyed), rec.Status.Phase)
			}
			if err := m.Down(ctx, "dev", true); err != nil || len(run.destroyed) != 1 {
				t.Fatalf("--force: %v, destroys = %d", err, len(run.destroyed))
			}
		})
	}
}

func TestDownUnknownCluster(t *testing.T) {
	m, _, _ := newManager(t, "203.0.113.7")
	if err := m.Down(context.Background(), "nope", false); err == nil || !strings.Contains(err.Error(), "no cluster named") {
		t.Fatalf("want not-found error, got %v", err)
	}
}

func TestUpRefusesOtherAccount(t *testing.T) {
	m, run, store := newManager(t, "203.0.113.7")
	c := eksCluster()
	c.Spec.AWS.AccountID = "999999999999"
	_, err := m.Up(context.Background(), c)
	if err == nil || !strings.Contains(err.Error(), "account 123456789012") {
		t.Fatalf("err = %v, want account mismatch", err)
	}
	if len(run.applied) != 0 {
		t.Fatal("applied in the wrong account")
	}
	if _, err := store.Get(context.Background(), "dev"); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("record written: %v", err)
	}
}

func TestUpResolvesTags(t *testing.T) {
	m, run, store := newManager(t, "203.0.113.7")
	m.DefaultTags = map[string]string{"team": "eng", "owner": "${owner}", "purpose": "k8scmdr", "cost_centre": "false"}
	m.RequiredTags = []string{"team", "owner", "purpose", "cost_centre"}
	c := eksCluster()
	c.Spec.AWS.Tags = map[string]string{"purpose": "k8scmdr-${cluster}"}

	if _, err := m.Up(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"team": "eng", "owner": "tom", "purpose": "k8scmdr-dev", "cost_centre": "false"}
	got := run.applied[0]["tags"].(map[string]string)
	if !maps.Equal(got, want) {
		t.Fatalf("tags = %v, want %v", got, want)
	}
	if run.applied[0]["account_id"] != "123456789012" {
		t.Fatalf("account_id = %v", run.applied[0]["account_id"])
	}
	rec, _ := store.Get(context.Background(), "dev")
	if !maps.Equal(rec.Spec.AWS.Tags, want) {
		t.Fatalf("record tags = %v, want the resolved tags", rec.Spec.AWS.Tags)
	}
}

func TestUpRefusesMissingRequiredTags(t *testing.T) {
	m, run, store := newManager(t, "203.0.113.7")
	m.DefaultTags = map[string]string{"team": "eng", "owner": ""}
	m.RequiredTags = []string{"team", "owner", "purpose"}
	_, err := m.Up(context.Background(), eksCluster())
	if err == nil || !strings.Contains(err.Error(), "missing required tags owner, purpose") {
		t.Fatalf("err = %v", err)
	}
	if len(run.applied) != 0 {
		t.Fatal("applied without required tags")
	}
	if _, err := store.Get(context.Background(), "dev"); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("record written: %v", err)
	}
}

func TestUpPreflightFailureRecordsNothing(t *testing.T) {
	m, run, store := newManager(t, "203.0.113.7")
	m.Preflight = func(context.Context, *v1alpha1.Cluster) error { return errors.New("denied") }
	if _, err := m.Up(context.Background(), eksCluster()); err == nil || !strings.Contains(err.Error(), "preflight: denied") {
		t.Fatalf("err = %v", err)
	}
	if len(run.applied) != 0 {
		t.Fatal("applied after a failed preflight")
	}
	if _, err := store.Get(context.Background(), "dev"); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("record written: %v", err)
	}
}

func TestIdentityFromARN(t *testing.T) {
	for arn, want := range map[string]string{
		"arn:aws:sts::1:assumed-role/AWSReservedSSO_Admin_abc/tom@example.com": "tom",
		"arn:aws:iam::1:user/ci-bot": "ci-bot",
	} {
		if got := identityFromARN("1", arn); got.User != want || got.Account != "1" {
			t.Errorf("%s: got %+v, want user %s", arn, got, want)
		}
	}
}

type fakePlatform struct {
	calls       []string
	installErr  error
	teardownErr error
}

func (f *fakePlatform) Install(_ context.Context, c *v1alpha1.Cluster, kc string) error {
	f.calls = append(f.calls, "install:"+filepath.Base(kc))
	return f.installErr
}

func (f *fakePlatform) Teardown(_ context.Context, c *v1alpha1.Cluster, kc string) error {
	f.calls = append(f.calls, "teardown:"+filepath.Base(kc))
	return f.teardownErr
}

func TestUpInstallsPlatform(t *testing.T) {
	m, _, _ := newManager(t, "203.0.113.7")
	p := &fakePlatform{}
	m.Platform = p
	got, err := m.Up(context.Background(), eksCluster())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(p.calls, ",") != "install:dev.yaml" || got.Status.Phase != "Ready" {
		t.Fatalf("calls = %v, phase = %s", p.calls, got.Status.Phase)
	}
}

func TestUpPlatformFailureIsDegraded(t *testing.T) {
	m, _, store := newManager(t, "203.0.113.7")
	m.Platform = &fakePlatform{installErr: errors.New("zot timed out")}
	if _, err := m.Up(context.Background(), eksCluster()); err == nil || !strings.Contains(err.Error(), "zot timed out") {
		t.Fatalf("err = %v", err)
	}
	rec, _ := store.Get(context.Background(), "dev")
	if rec.Status.Phase != "Degraded" || rec.Status.Conditions[0].Reason != "BootstrapFailed" {
		t.Fatalf("record: %s %+v", rec.Status.Phase, rec.Status.Conditions)
	}
}

func TestDownEmptiesClusterBeforeDestroy(t *testing.T) {
	ctx := context.Background()
	m, run, _ := newManager(t, "203.0.113.7")
	p := &fakePlatform{}
	m.Platform = p
	if _, err := m.Up(ctx, eksCluster()); err != nil {
		t.Fatal(err)
	}
	if err := m.Down(ctx, "dev", false); err != nil {
		t.Fatal(err)
	}
	if strings.Join(p.calls, ",") != "install:dev.yaml,teardown:dev.yaml" || len(run.destroyed) != 1 {
		t.Fatalf("calls = %v, destroys = %d", p.calls, len(run.destroyed))
	}
}

func TestDownTeardownFailureStopsDestroyUnlessForced(t *testing.T) {
	ctx := context.Background()
	m, run, store := newManager(t, "203.0.113.7")
	p := &fakePlatform{}
	m.Platform = p
	if _, err := m.Up(ctx, eksCluster()); err != nil {
		t.Fatal(err)
	}
	p.teardownErr = errors.New("volumes still present")
	if err := m.Down(ctx, "dev", false); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("err = %v", err)
	}
	if len(run.destroyed) != 0 {
		t.Fatal("destroyed although teardown failed")
	}
	if rec, _ := store.Get(ctx, "dev"); rec.Status.Phase != "Degraded" {
		t.Fatalf("phase = %s", rec.Status.Phase)
	}
	if err := m.Down(ctx, "dev", true); err != nil {
		t.Fatal(err)
	}
	if len(run.destroyed) != 1 {
		t.Fatal("--force did not destroy")
	}
}

func TestDownSkipsTeardownWhenNoClusterWasMade(t *testing.T) {
	ctx := context.Background()
	m, run, store := newManager(t, "203.0.113.7")
	p := &fakePlatform{}
	m.Platform = p
	m.ListSandboxes = nil
	c := eksCluster()
	c.Status.Phase = "Degraded" // apply failed before EKS existed: no API address
	if err := store.Put(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := m.Down(ctx, "dev", false); err != nil {
		t.Fatal(err)
	}
	if len(p.calls) != 0 || len(run.destroyed) != 1 {
		t.Fatalf("calls = %v, destroys = %d", p.calls, len(run.destroyed))
	}
}

// A machine that never ran `cluster up` for the cluster writes its
// kubeconfig from the record, and empties the cluster before destroy.
func TestDownFromAnotherMachineEmptiesTheCluster(t *testing.T) {
	ctx := context.Background()
	m, run, _ := newManager(t, "203.0.113.7")
	p := &fakePlatform{}
	m.Platform = p
	if _, err := m.Up(ctx, eksCluster()); err != nil {
		t.Fatal(err)
	}
	m.KubeconfigDir = t.TempDir()
	if err := m.Down(ctx, "dev", false); err != nil {
		t.Fatal(err)
	}
	if strings.Join(p.calls, ",") != "install:dev.yaml,teardown:dev.yaml" || len(run.destroyed) != 1 {
		t.Fatalf("calls = %v, destroys = %d", p.calls, len(run.destroyed))
	}
}

type dnsPlatform struct {
	fakePlatform
	removed []string
}

func (d *dnsPlatform) RemovePublicRecords(_ context.Context, c *v1alpha1.Cluster) error {
	d.removed = append(d.removed, c.Status.PublicRecords...)
	return nil
}

// With the record saying the endpoint is closed and no tunnel here, down
// refuses, whether or not this machine has a kubeconfig for the cluster;
// forced, it destroys without the teardown, and still removes the public
// DNS records.
func TestDownWithTheEndpointClosedByTheRecord(t *testing.T) {
	for _, otherMachine := range []bool{true, false} {
		ctx := context.Background()
		m, run, store := newManager(t, "203.0.113.7")
		p := &dnsPlatform{}
		m.Platform = p
		if _, err := m.Up(ctx, eksCluster()); err != nil {
			t.Fatal(err)
		}
		rec, _ := store.Get(ctx, "dev")
		rec.Annotations[AnnotationPublicAPI] = "closed"
		rec.Status.PublicRecords = []string{"shop.dev.sbx.example.com"}
		if err := store.Put(ctx, rec); err != nil {
			t.Fatal(err)
		}
		if otherMachine {
			m.KubeconfigDir = t.TempDir()
		}
		if err := m.Down(ctx, "dev", false); err == nil || !strings.Contains(err.Error(), "public API endpoint is closed") {
			t.Fatalf("other machine %v: err = %v", otherMachine, err)
		}
		if len(run.destroyed) != 0 {
			t.Fatal("destroyed without --force")
		}
		if err := m.Down(ctx, "dev", true); err != nil {
			t.Fatal(err)
		}
		if strings.Join(p.calls, ",") != "install:dev.yaml" || !slices.Equal(p.removed, []string{"shop.dev.sbx.example.com"}) || len(run.destroyed) != 1 {
			t.Fatalf("calls = %v, DNS removed = %v, destroys = %d", p.calls, p.removed, len(run.destroyed))
		}
	}
}

// Removing the VPN while the endpoint stays closed would leave no way in.
func TestUpRefusesRemovingTheVPNWhileTheEndpointIsClosed(t *testing.T) {
	ctx := context.Background()
	m, run, _ := newManager(t, "203.0.113.7")
	m.WireGuardDir = t.TempDir()
	up := true
	m.Dial = func(string) bool { return up }
	if err := os.WriteFile(filepath.Join(m.WireGuardDir, "k8scmdr-dev.conf"), []byte("[Peer]\nAllowedIPs = 10.99.0.1/32, 172.20.0.0/16\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	with := eksCluster()
	with.Spec.VPN = &v1alpha1.VPNSpec{}
	if _, err := m.Up(ctx, with); err != nil { // closes the endpoint: the tunnel is up
		t.Fatal(err)
	}
	applies := len(run.applied)
	if _, err := m.Up(ctx, eksCluster()); err == nil || !strings.Contains(err.Error(), "spec.vpn is removed while the API's public endpoint is closed") {
		t.Fatalf("err = %v", err)
	}
	if len(run.applied) != applies {
		t.Fatal("applied")
	}
	up = false // the tunnel down: up reopens the endpoint, so the VPN can go
	if _, err := m.Up(ctx, eksCluster()); err != nil {
		t.Fatal(err)
	}
}

func TestUpPassesFoundZoneToTerraform(t *testing.T) {
	m, run, _ := newManager(t, "203.0.113.7")
	m.LookupZone = func(_ context.Context, zone string) (string, error) {
		if zone != "sbx.example.com" {
			t.Errorf("looked up %q", zone)
		}
		return "Z0123", nil
	}
	got, err := m.Up(context.Background(), eksCluster())
	if err != nil {
		t.Fatal(err)
	}
	if run.applied[0]["hosted_zone_id"] != "Z0123" || got.Status.HostedZoneID != "Z0123" {
		t.Fatalf("hosted_zone_id = %v, status = %q", run.applied[0]["hosted_zone_id"], got.Status.HostedZoneID)
	}
}

func TestKubeconfigsWhenThePublicEndpointIsClosed(t *testing.T) {
	dir, wg := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "dev.yaml"), []byte("apiVersion: v1\nkind: Config\nclusters:\n- name: c\n  cluster: {server: https://public}\ncontexts:\n- name: c\n  context: {cluster: c}\ncurrent-context: c\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wg, "k8scmdr-dev.conf"), []byte("[Peer]\nAllowedIPs = 10.99.0.0/24, 172.20.0.1/32\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	up := false
	k := Kubeconfigs{Dir: dir, WireGuardDir: wg, Dial: func(string) bool { return up }}

	if p, err := k.Path("dev"); err != nil || filepath.Base(p) != "dev.yaml" {
		t.Fatalf("open endpoint, tunnel down: %q %v", p, err)
	}
	if err := k.SetPublicClosed("dev", true); err != nil {
		t.Fatal(err)
	}
	if _, err := k.Path("dev"); err == nil || !strings.Contains(err.Error(), "public API endpoint is closed") {
		t.Fatalf("closed endpoint, tunnel down: want a clear error, got %v", err)
	}
	up = true
	if p, err := k.Path("dev"); err != nil || filepath.Base(p) != "dev.vpn.yaml" {
		t.Fatalf("closed endpoint, tunnel up: %q %v", p, err)
	}
	if err := k.SetPublicClosed("dev", false); err != nil || k.PublicClosed("dev") {
		t.Fatalf("reopen: %v", err)
	}
}

func TestUpKeepsAClosedEndpointClosedWhileTheTunnelWorks(t *testing.T) {
	for _, tc := range []struct{ tunnel, failedApply bool }{{true, false}, {true, true}, {false, false}} {
		tunnel := tc.tunnel
		m, run, store := newManager(t, "203.0.113.7")
		p := &fakePlatform{}
		m.Platform = p
		m.WireGuardDir = t.TempDir()
		up := true
		m.Dial = func(string) bool { return up }
		if err := os.WriteFile(filepath.Join(m.WireGuardDir, "k8scmdr-dev.conf"), []byte("[Peer]\nAllowedIPs = 10.99.0.1/32, 172.20.0.0/16\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := m.Up(context.Background(), eksCluster()); err != nil {
			t.Fatal(err)
		}
		// The first up closed it, as `vpn join` does.
		c, _ := store.Get(context.Background(), "dev")
		if c.Annotations[AnnotationPublicAPI] != "closed" || !m.kubeconfigs().PublicClosed("dev") {
			t.Fatalf("tunnel %v: first up did not close the endpoint", tunnel)
		}
		run.applied, p.calls = nil, nil
		up = tunnel
		if tc.failedApply {
			// A failed apply by an older k8scmdr dropped the record's
			// annotation; this machine's marker still says closed.
			delete(c.Annotations, AnnotationPublicAPI)
			if err := store.Put(context.Background(), c); err != nil {
				t.Fatal(err)
			}
		}

		next := eksCluster()
		next.Spec.EKS.Version = "1.36"
		_, err := m.Up(context.Background(), next)
		if tunnel {
			if err != nil {
				t.Fatal(err)
			}
			if len(run.applied) != 1 || run.applied[0]["endpoint_public_access"] != false {
				t.Fatalf("tunnel up: applies = %v, want one with the endpoint closed", run.applied)
			}
			if len(p.calls) != 1 || p.calls[0] != "install:dev.vpn.yaml" {
				t.Fatalf("tunnel up: platform calls = %v, want an install through the tunnel", p.calls)
			}
			continue
		}
		// Tunnel down: up opens the endpoint again so it can get back in.
		if len(run.applied) == 0 || run.applied[0]["endpoint_public_access"] != true {
			t.Fatalf("tunnel down: applies = %v, want the endpoint opened", run.applied)
		}
	}
}

// A key Vars sets that the module does not declare is dropped, and a
// variable it does not set silently keeps its default.
func TestVarsMatchModuleVariables(t *testing.T) {
	dir := t.TempDir()
	if err := infra.Extract(infra.ModuleEKS, dir); err != nil {
		t.Fatal(err)
	}
	tf, err := os.ReadFile(filepath.Join(dir, "variables.tf"))
	if err != nil {
		t.Fatal(err)
	}
	// Left at their defaults on purpose.
	unset := []string{"registry_mirror"}
	var declared []string
	for _, m := range regexp.MustCompile(`(?m)^variable "([^"]+)"`).FindAllStringSubmatch(string(tf), -1) {
		if !slices.Contains(unset, m[1]) {
			declared = append(declared, m[1])
		}
	}
	slices.Sort(declared)
	if got := slices.Sorted(maps.Keys(Vars(eksCluster()))); !slices.Equal(got, declared) {
		t.Errorf("Vars sets %v\nthe module declares %v (less %v)", got, declared, unset)
	}
}

// closeFails is a runner whose apply that closes the public endpoint fails.
type closeFails struct{ *fakeRunner }

func (f closeFails) Apply(ctx context.Context, vars map[string]any) (map[string]string, error) {
	if vars["endpoint_public_access"] == false {
		return nil, errors.New("UpdateClusterConfig: throttled")
	}
	return f.fakeRunner.Apply(ctx, vars)
}

// Up's last step closing the endpoint can fail after the platform is
// installed; the record must not say Ready when up returns that failure.
func TestUpRecordsAFailedEndpointCloseAsDegraded(t *testing.T) {
	ctx := context.Background()
	m, run, store := newManager(t, "203.0.113.7")
	m.NewRunner = func(string, infra.Backend) infra.Runner { return closeFails{run} }
	m.Platform = &fakePlatform{}
	m.WireGuardDir = t.TempDir()
	m.Dial = func(string) bool { return true }
	if err := os.WriteFile(filepath.Join(m.WireGuardDir, "k8scmdr-dev.conf"), []byte("[Peer]\nAllowedIPs = 10.99.0.1/32, 172.20.0.0/16\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Up(ctx, eksCluster()); err == nil || !strings.Contains(err.Error(), "throttled") {
		t.Fatalf("err = %v, want the failed close", err)
	}
	c, err := store.Get(ctx, "dev")
	if err != nil {
		t.Fatal(err)
	}
	cond := c.Status.Conditions[0]
	if c.Status.Phase != "Degraded" || cond.Reason != "ClosePublicAPIFailed" || !strings.Contains(cond.Message, "throttled") {
		t.Fatalf("record: %s %+v; want Degraded by ClosePublicAPIFailed with the cause", c.Status.Phase, cond)
	}
}

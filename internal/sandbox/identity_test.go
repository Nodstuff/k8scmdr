package sandbox

import (
	"context"
	"slices"
	"strings"
	"testing"

	authv1 "k8s.io/api/authentication/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/core"
)

func TestShortName(t *testing.T) {
	for in, want := range map[string]string{
		"arn:aws:sts::123456789012:assumed-role/AWSReservedSSO_Admin_abc/carol@example.com": "carol",
		"arn:aws:sts::1:assumed-role/github-ci/ci-myrepo":                                   "ci-myrepo",
		"alice@example.com": "alice",
		"bob":               "bob",
	} {
		if got := ShortName(in); got != want {
			t.Errorf("ShortName(%q) = %q, want %q", in, got, want)
		}
	}
}

// eksUser is how EKS presents an IAM identity: an SSO session name's @ is
// a - in the username, and the raw session name is in extra.
func eksUser(username string) authv1.UserInfo {
	if !strings.HasPrefix(username, "arn:") {
		return authv1.UserInfo{Username: username}
	}
	session := username[strings.LastIndex(username, "/")+1:]
	return authv1.UserInfo{
		Username: strings.ReplaceAll(username, "@", "-"),
		Extra:    map[string]authv1.ExtraValue{"sessionName": {session}},
	}
}

func TestNameOf(t *testing.T) {
	sso := "arn:aws:sts::123456789012:assumed-role/AWSReservedSSO_Admin_abc/"
	for _, c := range []struct {
		u    authv1.UserInfo
		want string
	}{
		{eksUser(sso + "carol@example.com"), "carol"},
		{eksUser("arn:aws:sts::1:assumed-role/github-ci/ci-myrepo"), "ci-myrepo"},
		{authv1.UserInfo{Username: sso + "carol@example.com"}, "carol"}, // no extra: the username
		{authv1.UserInfo{Username: "alice@example.com"}, "alice"},
		{authv1.UserInfo{Username: "x", Extra: map[string]authv1.ExtraValue{"sessionname": {"bob@example.com"}}}, "bob"}, // impersonated
	} {
		if got := NameOf(c.u); got != c.want {
			t.Errorf("NameOf(%+v) = %q, want %q", c.u, got, c.want)
		}
	}
}

func envAs(username string, admins ...string) *Env {
	k := fake.NewClientset()
	k.PrependReactor("create", "selfsubjectreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &authv1.SelfSubjectReview{Status: authv1.SelfSubjectReviewStatus{UserInfo: eksUser(username)}}, nil
	})
	c := &v1alpha1.Cluster{Spec: v1alpha1.ClusterSpec{Owner: "carol", Admins: admins}}
	return &Env{Core: &core.Env{Cluster: c, Kube: k}}
}

func TestMayChange(t *testing.T) {
	ctx := context.Background()
	sso := "arn:aws:sts::1:assumed-role/AWSReservedSSO_Admin_abc/"
	for _, c := range []struct {
		who, owner string
		admins     []string
		ok         bool
	}{
		{sso + "alice@example.com", "alice", nil, true},                           // owner
		{sso + "alice@example.com", "bob", nil, false},                            // someone else's
		{sso + "carol@example.com", "bob", nil, true},                             // the cluster's owner is an admin
		{sso + "carol@example.com", "bob", []string{"carol"}, true},               // a listed admin
		{"system:serviceaccount:k8scmdr-system:k8scmdr-reaper", "bob", nil, true}, // the reaper
		{sso + "alice@example.com", "", nil, true},                                // no owner recorded
	} {
		err := mayChange(ctx, envAs(c.who, c.admins...), "demo", c.owner, "delete")
		if (err == nil) != c.ok {
			t.Errorf("%s on %s's sandbox: err = %v", c.who, c.owner, err)
		}
		if err != nil && !strings.Contains(err.Error(), "belongs to "+c.owner) {
			t.Errorf("unclear refusal: %v", err)
		}
	}
}

func TestVisible(t *testing.T) {
	ctx := context.Background()
	sso := "arn:aws:sts::1:assumed-role/AWSReservedSSO_Admin_abc/"
	rows := []Row{{Name: "a", Owner: "alice"}, {Name: "b", Owner: "bob"}}
	names := func(rs []Row) string {
		var n []string
		for _, r := range rs {
			n = append(n, r.Name)
		}
		return strings.Join(n, ",")
	}
	for who, want := range map[string]string{
		sso + "alice@example.com":                             "a",
		sso + "carol@example.com":                             "a,b",
		"system:serviceaccount:k8scmdr-system:k8scmdr-reaper": "a,b",
	} {
		got, err := Visible(ctx, envAs(who), slices.Clone(rows))
		if err != nil || names(got) != want {
			t.Errorf("%s sees %q (%v), want %q", who, names(got), err, want)
		}
	}
}

func TestDefaultName(t *testing.T) {
	for _, tc := range []struct{ user, proj, want string }{
		{"alice", "myapp", "alice-myapp"},
		{"Alice.Smith", "api", "alice-smith-api"},
		{"christopher", "billing-api", "christop-billing-api"},
		{"christopher", "billing-worker", "chris-billing-worker"},
		{"", "myapp", "me-myapp"},
	} {
		got := DefaultName(tc.user, tc.proj)
		if got != tc.want {
			t.Errorf("DefaultName(%q, %q) = %q, want %q", tc.user, tc.proj, got, tc.want)
		}
	}
	a := DefaultName("alice", "payments-reconciler")
	b := DefaultName("alice", "payments-reconciliation")
	c := DefaultName("bob", "payments-reconciler")
	if a == b || a == c || len(a) > 20 || !strings.HasPrefix(a, "payments-recon") {
		t.Errorf("long Project names: %q, %q, %q; want distinct names of at most 20 characters", a, b, c)
	}
}

package sandbox

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	authv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/core"
)

var t0 = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// nsOf makes a namespace with the given labels, created at t0 plus age.
func nsOf(name string, age time.Duration, labels ...string) corev1.Namespace {
	n := corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name: name, Labels: map[string]string{}, UID: types.UID("uid-" + name),
		CreationTimestamp: metav1.NewTime(t0.Add(age)),
	}}
	for i := 0; i+1 < len(labels); i += 2 {
		n.Labels[labels[i]] = labels[i+1]
	}
	return n
}

// ownNS is sandbox "app"'s own namespace, owned by alice.
func ownNS() corev1.Namespace {
	return nsOf("sbx-app", 0, LabelSandbox, "app", LabelOwner, "alice")
}

func TestSelectOwned(t *testing.T) {
	own := ownNS()
	for _, tc := range []struct {
		name string
		ns   corev1.Namespace
		keep string // part of the reason it is kept; empty: deleted
	}{
		{"labelled and owned by the same person", nsOf("app-one", time.Minute, LabelSandbox, "app", LabelOwner, "alice"), ""},
		{"no owner label", nsOf("app-two", time.Minute, LabelSandbox, "app"), ""},
		{"another person's owner label", nsOf("app-bob", time.Minute, LabelSandbox, "app", LabelOwner, "bob"), "belongs to bob"},
		{"kube-system", nsOf("kube-system", time.Minute, LabelSandbox, "app", LabelOwner, "alice"), "system or platform"},
		{"kube-anything", nsOf("kube-foo", time.Minute, LabelSandbox, "app"), "system or platform"},
		{"default", nsOf("default", time.Minute, LabelSandbox, "app"), "system or platform"},
		{"the platform's namespace", nsOf("k8scmdr-system", time.Minute, LabelSandbox, "app"), "system or platform"},
		{"the core's namespace", nsOf("k8scmdr-core", time.Minute, LabelSandbox, "app"), "system or platform"},
		{"an add-on's namespace", nsOf("cert-manager", time.Minute, LabelSandbox, "app"), "system or platform"},
		{"another sandbox's namespace", nsOf("sbx-other", time.Minute, LabelSandbox, "app"), "a sandbox's own namespace"},
		{"older than the sandbox", nsOf("payments", -time.Hour, LabelSandbox, "app"), "older than the sandbox"},
		{"older, even with the right owner", nsOf("payments2", -time.Hour, LabelSandbox, "app", LabelOwner, "alice"), "older than the sandbox"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := selectOwned([]corev1.Namespace{own, tc.ns}, "app", &own)
			if len(got) != 1 || got[0].Name != tc.ns.Name {
				t.Fatalf("selected %+v, want just %s (the sandbox's own namespace is not an extra)", got, tc.ns.Name)
			}
			if tc.keep == "" && got[0].Keep != "" {
				t.Errorf("kept: %s", got[0].Keep)
			}
			if tc.keep != "" && !strings.Contains(got[0].Keep, tc.keep) {
				t.Errorf("Keep = %q, want it to say %q", got[0].Keep, tc.keep)
			}
		})
	}
}

func TestSelectOwnedIgnoresOtherSandboxesAndUnlabelled(t *testing.T) {
	own := ownNS()
	got := selectOwned([]corev1.Namespace{
		own,
		nsOf("app-mine", time.Minute, LabelSandbox, "app"),
		nsOf("app-theirs", time.Minute, LabelSandbox, "other"),
		nsOf("plain", time.Minute),
	}, "app", &own)
	if len(got) != 1 || got[0].Name != "app-mine" {
		t.Errorf("selected %+v", got)
	}
}

func TestSelectOwnedWithNoSandbox(t *testing.T) {
	got := selectOwned([]corev1.Namespace{nsOf("app-one", time.Minute, LabelSandbox, "app")}, "app", nil)
	if len(got) != 1 || !strings.Contains(got[0].Keep, "does not exist") {
		t.Errorf("a namespace for a sandbox that does not exist must be kept: %+v", got)
	}
}

func TestSelectOwnedSandboxWithoutOwner(t *testing.T) {
	own := nsOf("sbx-app", 0, LabelSandbox, "app")
	got := selectOwned([]corev1.Namespace{
		nsOf("app-a", time.Minute, LabelSandbox, "app"),
		nsOf("app-b", time.Minute, LabelSandbox, "app", LabelOwner, "bob"),
	}, "app", &own)
	if got[0].Keep != "" || !strings.Contains(got[1].Keep, "belongs to bob") {
		t.Errorf("%+v", got)
	}
}

func TestOrphansAndIsSandbox(t *testing.T) {
	own := ownNS()
	nss := []corev1.Namespace{
		own,
		nsOf("app-one", time.Minute, LabelSandbox, "app"),
		nsOf("lost-one", time.Minute, LabelSandbox, "lost"),
		nsOf("lost-two", time.Minute, LabelSandbox, "lost"),
		// Labelled for a sandbox, in the shape of another's namespace.
		nsOf("sbx-impostor", time.Minute, LabelSandbox, "lost"),
	}
	got := OrphansOf(nss)
	var names []string
	for _, o := range got {
		names = append(names, o.Name)
		if o.Keep == "" {
			t.Errorf("orphan %s would be deleted", o.Name)
		}
	}
	if !slices.Equal(names, []string{"lost-one", "lost-two", "sbx-impostor"}) {
		t.Errorf("orphans = %v", names)
	}
	if !IsSandbox(&own) || IsSandbox(&nss[1]) || IsSandbox(&nss[4]) {
		t.Error("IsSandbox must accept only sbx-<label>")
	}
}

// fixture is a cluster with sandbox "app" (owner alice) and its release.
type fixture struct {
	e         *Env
	log       *bytes.Buffer
	uninstall []string // namespaces that existed when the release was uninstalled
	failHelm  error
	k         *fake.Clientset
	dyn       *dynamicfake.FakeDynamicClient
}

func newFixture(t *testing.T, user string, rec Record, nss ...corev1.Namespace) *fixture {
	t.Helper()
	f := &fixture{log: &bytes.Buffer{}}
	var objs []runtime.Object
	for i := range nss {
		objs = append(objs, &nss[i])
	}
	f.k = fake.NewClientset(objs...)
	f.k.PrependReactor("create", "selfsubjectreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &authv1.SelfSubjectReview{Status: authv1.SelfSubjectReviewStatus{UserInfo: authv1.UserInfo{Username: user}}}, nil
	})
	routes := schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}
	roles := schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterroles"}
	f.dyn = dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		routes: "HTTPRouteList", roles: "ClusterRoleList",
	})
	f.dyn.PrependReactor("delete-collection", "httproutes", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, nil })
	m := meta.NewDefaultRESTMapper(nil)
	m.AddSpecific(schema.GroupVersionKind{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRole"}, roles,
		schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterrole"}, meta.RESTScopeRoot)
	f.e = &Env{
		Core: &core.Env{Cluster: &v1alpha1.Cluster{}, Kube: f.k, Log: f.log},
		Log:  f.log, Dynamic: f.dyn, Mapper: m,
		Uninstall: func(ctx context.Context, name, ns string) error {
			all, _ := f.k.CoreV1().Namespaces().List(ctx, metav1.ListOptions{})
			for _, n := range all.Items {
				f.uninstall = append(f.uninstall, n.Name)
			}
			return f.failHelm
		},
	}
	if rec.Release != "" {
		if rec.Sandbox == nil {
			rec.Sandbox = &v1alpha1.Sandbox{}
		}
		if err := save(context.Background(), f.e, "sbx-app", &rec); err != nil {
			t.Fatal(err)
		}
		// The API server turns stringData into data; the fake does not.
		sec, err := f.k.CoreV1().Secrets("sbx-app").Get(context.Background(), RecordName, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		sec.Data = map[string][]byte{}
		for k, v := range sec.StringData {
			sec.Data[k] = []byte(v)
		}
		if _, err := f.k.CoreV1().Secrets("sbx-app").Update(context.Background(), sec, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *fixture) names(t *testing.T) []string {
	t.Helper()
	l, err := f.k.CoreV1().Namespaces().List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, n := range l.Items {
		out = append(out, n.Name)
	}
	slices.Sort(out)
	return out
}

func clusterNamespaces() []corev1.Namespace {
	return []corev1.Namespace{
		ownNS(),
		nsOf("app-one", time.Minute, LabelSandbox, "app", LabelOwner, "alice"), // deleted
		nsOf("app-two", time.Minute, LabelSandbox, "app"),                      // deleted
		nsOf("app-bob", time.Minute, LabelSandbox, "app", LabelOwner, "bob"),   // kept
		nsOf("kube-system", -time.Hour, LabelSandbox, "app"),                   // kept
		nsOf("k8scmdr-system", -time.Hour, LabelSandbox, "app"),                // kept
		nsOf("old", -time.Hour, LabelSandbox, "app"),                           // kept
		nsOf("app-elsewhere", time.Minute, LabelSandbox, "other"),              // another sandbox's
		nsOf("sbx-other", time.Minute, LabelSandbox, "other", LabelOwner, "alice"),
		nsOf("unrelated", time.Minute),
	}
}

func TestDownDeletesOwnedNamespacesAfterTheRelease(t *testing.T) {
	f := newFixture(t, "system:serviceaccount:k8scmdr-system:k8scmdr-reaper",
		Record{Release: "demo", ClusterScoped: []ClusterObject{{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRole", Name: "demo-sbx-app"}}},
		clusterNamespaces()...)
	if err := Down(context.Background(), f.e, "app"); err != nil {
		t.Fatalf("%v\n%s", err, f.log)
	}
	want := []string{"app-bob", "app-elsewhere", "k8scmdr-system", "kube-system", "old", "sbx-other", "unrelated"}
	if got := f.names(t); !slices.Equal(got, want) {
		t.Errorf("left %v, want %v\n%s", got, want, f.log)
	}
	// The release went first, while everything was still there.
	if !slices.Contains(f.uninstall, "app-one") || !slices.Contains(f.uninstall, "sbx-app") {
		t.Errorf("uninstall saw %v: it must run before any namespace is deleted", f.uninstall)
	}
	for _, kept := range []string{"app-bob: it belongs to bob", "kube-system: a system or platform", "old: it is older"} {
		if !strings.Contains(f.log.String(), "leaving namespace "+kept) {
			t.Errorf("log does not say why %q is left:\n%s", kept, f.log)
		}
	}
}

func TestDownStopsWhenTheReleaseWillNotGo(t *testing.T) {
	f := newFixture(t, "system:serviceaccount:k8scmdr-system:k8scmdr-reaper",
		Record{Release: "demo", ClusterScoped: []ClusterObject{{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRole", Name: "demo-sbx-app"}}},
		clusterNamespaces()...)
	f.failHelm = errors.New("timed out waiting for the condition")
	err := Down(context.Background(), f.e, "app")
	if err == nil || !strings.Contains(err.Error(), "cluster-scoped") {
		t.Fatalf("err = %v, want a refusal that names the cluster-scoped objects", err)
	}
	if got := f.names(t); len(got) != len(clusterNamespaces()) {
		t.Errorf("a namespace was deleted although the release is still there: %v", got)
	}
}

func TestDownWithNothingClusterScopedGoesOnWhenUninstallFails(t *testing.T) {
	f := newFixture(t, "system:serviceaccount:k8scmdr-system:k8scmdr-reaper", Record{Release: "demo"}, clusterNamespaces()...)
	f.failHelm = errors.New("boom")
	if err := Down(context.Background(), f.e, "app"); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(f.names(t), "sbx-app") {
		t.Error("the namespace removes what the release made; it should be gone")
	}
}

func TestDownWithoutARecordStillDeletesOwnedNamespaces(t *testing.T) {
	f := newFixture(t, "system:serviceaccount:k8scmdr-system:k8scmdr-reaper", Record{}, clusterNamespaces()...)
	if err := Down(context.Background(), f.e, "app"); err != nil {
		t.Fatal(err)
	}
	if got := f.names(t); slices.Contains(got, "app-one") || slices.Contains(got, "sbx-app") || !slices.Contains(got, "app-bob") {
		t.Errorf("left %v", got)
	}
}

func TestDownOfASandboxThatIsGoneTouchesNothing(t *testing.T) {
	nss := clusterNamespaces()[1:] // no sbx-app
	f := newFixture(t, "alice", Record{}, nss...)
	tenant := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "tenant-app", Namespace: core.Namespace}}
	if _, err := f.k.CoreV1().Secrets(core.Namespace).Create(context.Background(), tenant, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	err := Down(context.Background(), f.e, "app")
	if err == nil || !strings.Contains(err.Error(), "no sandbox app") {
		t.Fatalf("err = %v, want one that says there is no such sandbox", err)
	}
	if got := f.names(t); len(got) != len(nss) {
		t.Errorf("deleted %d namespaces for a sandbox that does not exist", len(nss)-len(got))
	}
	if _, err := f.k.CoreV1().Secrets(core.Namespace).Get(context.Background(), "tenant-app", metav1.GetOptions{}); err != nil {
		t.Errorf("the tenant of that name was deleted: %v", err)
	}
}

func TestDownRefusesSomeoneElsesSandboxAndDeletesNothing(t *testing.T) {
	f := newFixture(t, "bob", Record{Release: "demo"}, clusterNamespaces()...)
	err := Down(context.Background(), f.e, "app")
	if err == nil || !strings.Contains(err.Error(), "belongs to alice") {
		t.Fatalf("err = %v", err)
	}
	if got := f.names(t); len(got) != len(clusterNamespaces()) || len(f.uninstall) != 0 {
		t.Errorf("something was deleted: %v, uninstall saw %v", got, f.uninstall)
	}
}

func TestDownNeverDeletesANamespaceWhoseUIDChanged(t *testing.T) {
	// The namespace is deleted with its UID as a precondition, so one
	// replaced between listing and deleting is left alone.
	f := newFixture(t, "system:serviceaccount:k8scmdr-system:k8scmdr-reaper", Record{}, clusterNamespaces()...)
	var pre []*metav1.Preconditions
	f.k.PrependReactor("delete", "namespaces", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if d, ok := a.(k8stesting.DeleteActionImpl); ok {
			pre = append(pre, d.DeleteOptions.Preconditions)
		}
		return false, nil, nil
	})
	if err := Down(context.Background(), f.e, "app"); err != nil {
		t.Fatal(err)
	}
	if len(pre) == 0 {
		t.Fatal("no namespace deleted")
	}
	for _, p := range pre[:len(pre)-1] { // the last is the sandbox's own
		if p == nil || p.UID == nil || *p.UID == "" {
			t.Errorf("an owned namespace was deleted with no UID precondition")
		}
	}
}

func TestOwnedStatus(t *testing.T) {
	f := newFixture(t, "alice",
		Record{Release: "demo", ClusterScoped: []ClusterObject{
			{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRole", Name: "demo-sbx-app"},
			{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRole", Name: "demo-sbx-app-2"},
		}}, clusterNamespaces()...)
	roles := schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterroles"}
	for name, sbx := range map[string]string{"demo-sbx-app": "app", "demo-sbx-app-2": "app", "demo-sbx-other": "other"} {
		u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRole", "metadata": map[string]any{"name": name, "labels": map[string]any{LabelSandbox: sbx}}}}
		if _, err := f.dyn.Resource(roles).Create(context.Background(), u, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	x, err := Owned(context.Background(), f.e, "app")
	if err != nil {
		t.Fatal(err)
	}
	var objs, nss []string
	for _, o := range x.Objects {
		objs = append(objs, o.Kind+"/"+o.Name)
	}
	for _, n := range x.Namespaces {
		nss = append(nss, n.Name)
	}
	if !slices.Equal(objs, []string{"ClusterRole/demo-sbx-app", "ClusterRole/demo-sbx-app-2"}) {
		t.Errorf("objects = %v (another sandbox's must not show)", objs)
	}
	if !slices.Equal(nss, []string{"app-bob", "app-one", "app-two", "k8scmdr-system", "kube-system", "old"}) {
		t.Errorf("namespaces = %v", nss)
	}
}

func TestListShowsOnlySandboxes(t *testing.T) {
	f := newFixture(t, "alice", Record{}, clusterNamespaces()...)
	rows, err := List(context.Background(), f.e)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, r := range rows {
		names = append(names, r.Name)
	}
	// sbx-other is another sandbox's namespace; app-one and the rest only
	// carry labels.
	if !slices.Equal(names, []string{"app", "other"}) {
		t.Errorf("rows = %v", names)
	}
}

func TestListCountsEachSandboxsPodsInThreeRequests(t *testing.T) {
	f := newFixture(t, "alice", Record{Release: "demo", DeployedAt: t0}, clusterNamespaces()...)
	pod := func(ns, name string, ready bool, waiting string) *corev1.Pod {
		p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}}
		if ready {
			p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
		}
		if waiting != "" {
			p.Status.ContainerStatuses = []corev1.ContainerStatus{{State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: waiting}}}}
		}
		return p
	}
	for _, p := range []*corev1.Pod{
		pod("sbx-app", "api-0", true, ""), pod("sbx-app", "web-0", false, "CrashLoopBackOff"),
		pod("sbx-other", "db-0", true, ""), pod("app-one", "stray-0", false, "ImagePullBackOff"),
	} {
		if _, err := f.k.CoreV1().Pods(p.Namespace).Create(context.Background(), p, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	f.k.ClearActions()
	rows, err := List(context.Background(), f.e)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(f.k.Actions()); n != 3 {
		t.Errorf("%d requests, want 3 however many sandboxes there are", n)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	app, other := rows[0], rows[1]
	if app.Ready != 1 || app.Total != 2 || app.Problem != "web-0: CrashLoopBackOff" || !app.DeployedAt.Equal(t0) {
		t.Errorf("app = %+v", app)
	}
	if other.Ready != 1 || other.Total != 1 || other.Problem != "" || !other.DeployedAt.IsZero() {
		t.Errorf("other = %+v (a pod outside the sandbox's namespace must not count)", other)
	}
}

func TestRecordKeepsClusterScoped(t *testing.T) {
	f := newFixture(t, "alice", Record{Release: "demo", ClusterScoped: []ClusterObject{{APIVersion: "v1", Kind: "ClusterRole", Name: "x"}}}, ownNS())
	rec, err := Get(context.Background(), f.e, "app")
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.ClusterScoped) != 1 || rec.ClusterScoped[0].Name != "x" {
		t.Errorf("record = %+v", rec)
	}
}

// helmError is what Helm prints for an object another release owns, as
// action.existingResourceConflict builds it.
func helmError(kind, name, otherNS string) error {
	return errors.New(kind + ` "` + name + `" in namespace "" exists and cannot be imported into the current release: invalid ownership metadata; ` +
		`annotation validation error: key "meta.helm.sh/release-namespace" must equal "sbx-b": current value is "` + otherNS + `"`)
}

func TestExplainConflict(t *testing.T) {
	err := explainConflict(helmError("ClusterRole", "myapp-signer", "sbx-a"), "b")
	if err == nil {
		t.Fatal("not recognised")
	}
	for _, want := range []string{`ClusterRole "myapp-signer"`, "sandbox a (namespace sbx-a)", "sandbox b cannot install it", "{{ .Release.Namespace }}", "Nothing was installed"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message lacks %q:\n%s", want, err)
		}
	}
	if strings.Contains(err.Error(), "invalid ownership metadata") {
		t.Errorf("Helm's own wording should not leak through:\n%s", err)
	}

	err = explainConflict(helmError("ClusterTrustBundle", "x", "apps"), "b")
	if err == nil || !strings.Contains(err.Error(), "a release in namespace apps") {
		t.Errorf("a release outside k8scmdr: %v", err)
	}

	err = explainConflict(errors.New(`ClusterRole "x" in namespace "" exists and cannot be imported into the current release: invalid ownership metadata; label validation error: missing key "app.kubernetes.io/managed-by": must be set to "Helm"`), "b")
	if err == nil || !strings.Contains(err.Error(), "not part of a Helm release") {
		t.Errorf("an object made by hand: %v", err)
	}

	if explainConflict(errors.New("context deadline exceeded"), "b") != nil {
		t.Error("an unrelated error was rewritten")
	}
}

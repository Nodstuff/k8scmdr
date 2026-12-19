package reaper

import (
	"bytes"
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	authv1 "k8s.io/api/authentication/v1"
	certv1 "k8s.io/api/certificates/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/core"
	"github.com/Nodstuff/k8scmdr/internal/platform"
	"github.com/Nodstuff/k8scmdr/internal/sandbox"
)

func ns(name, sbx, expires string) corev1.Namespace {
	n := corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{}}}
	if sbx != "" {
		n.Labels[sandbox.LabelSandbox] = sbx
	}
	if expires != "" {
		n.Annotations = map[string]string{sandbox.AnnotationExpiresAt: expires}
	}
	return n
}

func TestDue(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	got := Due([]corev1.Namespace{
		ns("sbx-late", "late", "2026-12-09T11:59:00Z"),
		ns("sbx-early", "early", "2026-12-09T10:00:00Z"),
		ns("sbx-now", "now", "2026-12-09T12:00:00Z"),
		ns("sbx-future", "future", "2026-12-09T12:00:01Z"),
		ns("sbx-forever", "forever", ""),
		ns("sbx-garbage", "garbage", "tomorrow"),
		ns("other", "", "2026-12-01T00:00:00Z"),
	}, now)
	want := []string{"early", "late", "now"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Due = %v, want %v", got, want)
	}
}

func TestDueIgnoresNamespacesThatOnlyCarryTheLabel(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	// An app's namespace copied the sandbox's labels, expiry included.
	got := Due([]corev1.Namespace{
		ns("sbx-app", "app", "2026-12-09T10:00:00Z"),
		ns("app-hub", "app", "2026-12-09T10:00:00Z"),
	}, now)
	if !reflect.DeepEqual(got, []string{"app"}) {
		t.Fatalf("Due = %v, want app once", got)
	}
}

func TestSweepUninstallsThenDeletesOwnedNamespaces(t *testing.T) {
	now := time.Now()
	expired := now.Add(-time.Hour).UTC().Format(time.RFC3339)
	future := now.Add(time.Hour).UTC().Format(time.RFC3339)
	label := func(n corev1.Namespace, kv ...string) corev1.Namespace {
		for i := 0; i+1 < len(kv); i += 2 {
			n.Labels[kv[i]] = kv[i+1]
		}
		return n
	}
	nss := []corev1.Namespace{
		label(ns("sbx-app", "app", expired), sandbox.LabelOwner, "alice"),
		label(ns("sbx-live", "live", future), sandbox.LabelOwner, "alice"),
		label(ns("app-hub", "app", ""), sandbox.LabelOwner, "alice"),
		label(ns("live-hub", "live", ""), sandbox.LabelOwner, "alice"),
		label(ns("lost-hub", "lost", ""), sandbox.LabelOwner, "alice"),
		label(ns("kube-system", "app", ""), sandbox.LabelOwner, "alice"),
	}
	var objs []runtime.Object
	for i := range nss {
		objs = append(objs, &nss[i])
	}
	objs = append(objs, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: sandbox.RecordName, Namespace: "sbx-app"},
		Data:       map[string][]byte{"release": []byte("demo"), "sandbox.yaml": []byte("{}")},
	})
	k := fake.NewClientset(objs...)
	k.PrependReactor("create", "selfsubjectreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &authv1.SelfSubjectReview{Status: authv1.SelfSubjectReviewStatus{UserInfo: authv1.UserInfo{Username: "system:serviceaccount:k8scmdr-system:k8scmdr-reaper"}}}, nil
	})
	routes := schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{routes: "HTTPRouteList"})
	dyn.PrependReactor("delete-collection", "httproutes", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, nil })

	var uninstalled []string
	var seen []string
	log := &bytes.Buffer{}
	e := &sandbox.Env{
		Core: &core.Env{Cluster: &v1alpha1.Cluster{}, Kube: k, Log: log},
		Log:  log, Dynamic: dyn,
		Uninstall: func(ctx context.Context, name, ns string) error {
			uninstalled = append(uninstalled, name+"@"+ns)
			all, err := k.CoreV1().Namespaces().List(ctx, metav1.ListOptions{})
			if err != nil {
				return err
			}
			for _, n := range all.Items {
				seen = append(seen, n.Name)
			}
			return nil
		},
	}
	reported = ""
	if err := Sweep(context.Background(), e, now); err != nil {
		t.Fatalf("%v\n%s", err, log)
	}
	// Only the expired sandbox goes, and its release is uninstalled while
	// its namespaces are all still there.
	if !slices.Equal(uninstalled, []string{"demo@sbx-app"}) {
		t.Errorf("uninstalled %v", uninstalled)
	}
	if !slices.Contains(seen, "app-hub") || !slices.Contains(seen, "sbx-app") {
		t.Errorf("the release was uninstalled after namespaces went: saw %v", seen)
	}
	l, err := k.CoreV1().Namespaces().List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, n := range l.Items {
		left = append(left, n.Name)
	}
	slices.Sort(left)
	want := []string{"kube-system", "live-hub", "lost-hub", "sbx-live"}
	if !slices.Equal(left, want) {
		t.Errorf("left %v, want %v\n%s", left, want, log)
	}
	if !strings.Contains(log.String(), "namespace lost-hub is labelled for a sandbox that does not exist; leaving it") {
		t.Errorf("orphan not reported:\n%s", log)
	}
	// Reported once, not on every sweep. (The first sweep's own teardown
	// changed what is orphaned, so it takes one more to settle.)
	if err := Sweep(context.Background(), e, now); err != nil {
		t.Fatal(err)
	}
	log.Reset()
	if err := Sweep(context.Background(), e, now); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(log.String(), "lost-hub") {
		t.Errorf("orphan reported again:\n%s", log)
	}
}

func TestSweepLeavesASandboxExtendedAfterItWasListed(t *testing.T) {
	now := time.Now()
	stale := ns("sbx-app", "app", now.Add(-time.Hour).UTC().Format(time.RFC3339))
	extended := ns("sbx-app", "app", now.Add(time.Hour).UTC().Format(time.RFC3339))
	k := fake.NewClientset(&extended)
	// The list the sweep starts from was taken before the extend.
	k.PrependReactor("list", "namespaces", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &corev1.NamespaceList{Items: []corev1.Namespace{stale}}, nil
	})
	log := &bytes.Buffer{}
	e := &sandbox.Env{
		Core: &core.Env{Cluster: &v1alpha1.Cluster{}, Kube: k, Log: log}, Log: log,
		Uninstall: func(context.Context, string, string) error {
			t.Error("the release of an extended sandbox was uninstalled")
			return nil
		},
	}
	reported = ""
	if err := Sweep(context.Background(), e, now); err != nil {
		t.Fatalf("%v\n%s", err, log)
	}
	if _, err := k.CoreV1().Namespaces().Get(context.Background(), "sbx-app", metav1.GetOptions{}); err != nil {
		t.Errorf("the extended sandbox's namespace is gone: %v\n%s", err, log)
	}
	if !strings.Contains(log.String(), "was extended or redeployed; leaving it") {
		t.Errorf("not logged:\n%s", log)
	}
}

func TestSyncClientCALogsALastingErrorOnce(t *testing.T) {
	ctx := context.Background()
	k := fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: platform.Namespace}})
	var log bytes.Buffer
	c := &v1alpha1.Cluster{Spec: v1alpha1.ClusterSpec{Gateway: &v1alpha1.GatewaySpec{
		ClientCertificates: &v1alpha1.ClientCertificates{TrustBundles: []string{"workload-ca"}},
	}}}
	e := &sandbox.Env{Core: &core.Env{Cluster: c, Kube: k, Log: &log}, Log: &log}

	last := SyncClientCA(ctx, e, "")
	last = SyncClientCA(ctx, e, last)
	if last == "" || strings.Count(log.String(), "client CA:") != 1 {
		t.Fatalf("last=%q, log:\n%s", last, log.String())
	}

	if _, err := k.CertificatesV1().ClusterTrustBundles().Create(ctx, &certv1.ClusterTrustBundle{
		ObjectMeta: metav1.ObjectMeta{Name: "workload-ca"}, Spec: certv1.ClusterTrustBundleSpec{TrustBundle: "PEM"},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if last = SyncClientCA(ctx, e, last); last != "" || !strings.Contains(log.String(), "copied workload-ca") {
		t.Fatalf("last=%q, log:\n%s", last, log.String())
	}
	if cm, err := k.CoreV1().ConfigMaps(platform.Namespace).Get(ctx, platform.ClientCAConfigMap, metav1.GetOptions{}); err != nil || cm.Data[platform.ClientCAKey] != "PEM\n" {
		t.Fatalf("copy = %v, %v", cm, err)
	}
}

package platform

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

var (
	cnpgClusters    = schema.GroupVersionResource{Group: "postgresql.cnpg.io", Version: "v1", Resource: "clusters"}
	esoExternal     = schema.GroupVersionResource{Group: "external-secrets.io", Version: "v1", Resource: "externalsecrets"}
	esoClusterStore = schema.GroupVersionResource{Group: "external-secrets.io", Version: "v1", Resource: "clustersecretstores"}
)

func object(gvr schema.GroupVersionResource, kind, ns, name string) *unstructured.Unstructured {
	o := &unstructured.Unstructured{}
	o.SetAPIVersion(gvr.GroupVersion().String())
	o.SetKind(kind)
	o.SetNamespace(ns)
	o.SetName(name)
	return o
}

func newDynamic(objs ...runtime.Object) *dynamicfake.FakeDynamicClient {
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		cnpgClusters:    "ClusterList",
		esoExternal:     "ExternalSecretList",
		esoClusterStore: "ClusterSecretStoreList",
		crdGVR:          "CustomResourceDefinitionList",
	}, objs...)
}

// serve makes discovery say the cluster serves the operators' kinds.
func serve(k *fake.Clientset) {
	verbs := metav1.Verbs{"get", "list", "delete"}
	k.Resources = []*metav1.APIResourceList{
		{GroupVersion: "postgresql.cnpg.io/v1", APIResources: []metav1.APIResource{
			{Name: "clusters", Kind: "Cluster", Namespaced: true, Verbs: verbs},
			{Name: "clusters/status", Kind: "Cluster", Namespaced: true, Verbs: verbs},
		}},
		{GroupVersion: "external-secrets.io/v1", APIResources: []metav1.APIResource{
			{Name: "externalsecrets", Kind: "ExternalSecret", Namespaced: true, Verbs: verbs},
			{Name: "clustersecretstores", Kind: "ClusterSecretStore", Verbs: verbs},
		}},
		{GroupVersion: "v1", APIResources: []metav1.APIResource{{Name: "pods", Namespaced: true, Verbs: verbs}}},
	}
}

func names(cs []Component) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Release)
	}
	return out
}

func TestComponentsWithOperators(t *testing.T) {
	base := Options{Cluster: "dev", Zone: "sbx.example.com", Gateway: portus}
	for _, tc := range []struct {
		name string
		ops  OperatorsOptions
		want string
	}{
		{"none", OperatorsOptions{}, "cert-manager,portus-gateway,zot,k8scmdr-platform"},
		{"cnpg", OperatorsOptions{CloudNativePG: &CloudNativePGOptions{Version: CloudNativePGVersion}},
			"cert-manager,cnpg,portus-gateway,zot,k8scmdr-platform"},
		{"eso", OperatorsOptions{ExternalSecrets: &ExternalSecretsOptions{Version: ExternalSecretsVersion, Region: "eu-west-2"}},
			"cert-manager,external-secrets,portus-gateway,zot,k8scmdr-platform"},
		{"both", OperatorsOptions{
			CloudNativePG:   &CloudNativePGOptions{Version: CloudNativePGVersion},
			ExternalSecrets: &ExternalSecretsOptions{Version: ExternalSecretsVersion, Region: "eu-west-2"},
		}, "cert-manager,cnpg,external-secrets,portus-gateway,zot,k8scmdr-platform"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := base
			o.Operators = tc.ops
			cs := Components(o)
			if got := strings.Join(names(cs), ","); got != tc.want {
				t.Fatalf("order = %s, want %s", got, tc.want)
			}
			for _, c := range cs {
				if c.Chart != "" && c.Version == "" {
					t.Errorf("%s: chart is not pinned", c.Release)
				}
			}
		})
	}
}

func TestOperatorComponents(t *testing.T) {
	cs := Components(Options{Operators: OperatorsFor(operatorCluster(&v1alpha1.OperatorsSpec{
		CloudNativePG:   &v1alpha1.OperatorSpec{},
		ExternalSecrets: &v1alpha1.ExternalSecretsSpec{OperatorSpec: v1alpha1.OperatorSpec{Version: "2.14.0"}},
	}))})
	by := map[string]Component{}
	for _, c := range cs {
		by[c.Release] = c
	}
	pg := by["cnpg"]
	if pg.Namespace != "cnpg-system" || pg.Chart != "cloudnative-pg" || pg.RepoURL != "https://cloudnative-pg.github.io/charts" || pg.Version != CloudNativePGVersion {
		t.Errorf("cnpg = %+v", pg)
	}
	es := by["external-secrets"]
	if es.Namespace != "external-secrets" || es.Chart != "external-secrets" || es.RepoURL != "https://charts.external-secrets.io" || es.Version != "2.14.0" {
		t.Errorf("external-secrets = %+v (a spec version overrides the pin)", es)
	}
	// The Pod Identity association in Terraform names this service account.
	if sa := es.Values["serviceAccount"].(map[string]any)["name"]; sa != "external-secrets" {
		t.Errorf("service account = %v, want the one Terraform's association names", sa)
	}
}

func operatorCluster(o *v1alpha1.OperatorsSpec) *v1alpha1.Cluster {
	return &v1alpha1.Cluster{Spec: v1alpha1.ClusterSpec{
		AWS:       &v1alpha1.AWSSpec{AccountID: "123456789012", Region: "eu-west-2"},
		Operators: o,
	}}
}

func TestOperatorsForPinsVersions(t *testing.T) {
	if got := OperatorsFor(operatorCluster(nil)); got.CloudNativePG != nil || got.ExternalSecrets != nil {
		t.Errorf("no spec.operators must install nothing: %+v", got)
	}
	got := OperatorsFor(operatorCluster(&v1alpha1.OperatorsSpec{ExternalSecrets: &v1alpha1.ExternalSecretsSpec{}}))
	if got.CloudNativePG != nil || got.ExternalSecrets == nil || got.ExternalSecrets.Version != ExternalSecretsVersion || got.ExternalSecrets.Region != "eu-west-2" {
		t.Errorf("got %+v", got)
	}
}

func TestSecretStoresRenderOnlyWithExternalSecrets(t *testing.T) {
	without := render(t, Options{Cluster: "dev", Zone: "sbx.example.com"})
	if strings.Contains(without, "ClusterSecretStore") {
		t.Error("a store renders although external-secrets is off")
	}
	out := render(t, Options{Cluster: "dev", Zone: "sbx.example.com",
		Operators: OperatorsOptions{ExternalSecrets: &ExternalSecretsOptions{Version: ExternalSecretsVersion, Region: "eu-west-2"}}})
	for _, want := range []string{
		"kind: ClusterSecretStore", "name: aws-secrets-manager", "service: SecretsManager",
		"name: aws-parameter-store", "service: ParameterStore", `region: "eu-west-2"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	// The default credential chain finds the Pod Identity credentials.
	for _, unwanted := range []string{"auth:", "secretRef", "jwt"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("stores must name no credentials, found %q", unwanted)
		}
	}
}

func TestOperatorForGroup(t *testing.T) {
	for apiVersion, want := range map[string]string{
		"postgresql.cnpg.io/v1":                   "cloudnativePG",
		"external-secrets.io/v1":                  "externalSecrets",
		"external-secrets.io/v1beta1":             "externalSecrets",
		"generators.external-secrets.io/v1alpha1": "externalSecrets",
		"cert-manager.io/v1":                      "",
		"v1":                                      "",
	} {
		if got := OperatorForGroup(apiVersion); got != want {
			t.Errorf("OperatorForGroup(%q) = %q, want %q", apiVersion, got, want)
		}
	}
}

func TestRemovedOperators(t *testing.T) {
	both := OperatorsOptions{CloudNativePG: &CloudNativePGOptions{}, ExternalSecrets: &ExternalSecretsOptions{}}
	for _, tc := range []struct {
		name       string
		prev, next OperatorsOptions
		want       []string
	}{
		{"unchanged", both, both, nil},
		{"added", OperatorsOptions{}, both, nil},
		{"one off", both, OperatorsOptions{CloudNativePG: &CloudNativePGOptions{}}, []string{"externalSecrets"}},
		{"all off", both, OperatorsOptions{}, []string{"cloudnativePG", "externalSecrets"}},
	} {
		var got []string
		for _, op := range removed(tc.prev, tc.next) {
			got = append(got, op.Field)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: removed %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestRefuseRemovalWhileObjectsRemain(t *testing.T) {
	ctx := context.Background()
	k := fake.NewClientset()
	serve(k)
	d := newDynamic(
		object(cnpgClusters, "Cluster", "sbx-demo", "pg"),
		object(esoClusterStore, "ClusterSecretStore", "", SecretsManagerStore),
		object(esoClusterStore, "ClusterSecretStore", "", ParameterStoreStore),
	)
	c := operatorClients{disc: k.Discovery(), dyn: d}

	// k8scmdr's own stores do not count as use.
	if err := c.refuseIfInUse(ctx, []operator{esoOperator}); err != nil {
		t.Fatalf("own stores refused the removal: %v", err)
	}
	err := c.refuseIfInUse(ctx, []operator{cnpgOperator, esoOperator})
	if !errors.Is(err, ErrOperatorInUse) {
		t.Fatalf("err = %v, want ErrOperatorInUse", err)
	}
	if msg := err.Error(); !strings.Contains(msg, "spec.operators.cloudnativePG") || !strings.Contains(msg, "clusters sbx-demo/pg") || strings.Contains(msg, "externalSecrets") {
		t.Errorf("message does not name the field and the object: %s", msg)
	}
	// Another store is the user's.
	d2 := newDynamic(object(esoClusterStore, "ClusterSecretStore", "", "vault"))
	if err := (operatorClients{disc: k.Discovery(), dyn: d2}).refuseIfInUse(ctx, []operator{esoOperator}); !errors.Is(err, ErrOperatorInUse) {
		t.Errorf("a user's store must refuse the removal, got %v", err)
	}
	// Not installed: nothing is served, so nothing is in use.
	if err := (operatorClients{disc: fake.NewClientset().Discovery(), dyn: newDynamic()}).refuseIfInUse(ctx, []operator{cnpgOperator, esoOperator}); err != nil {
		t.Errorf("operators that are not installed refused: %v", err)
	}
}

func TestDeleteCRDsLeavesOtherGroups(t *testing.T) {
	crd := func(name, group string) *unstructured.Unstructured {
		o := object(crdGVR, "CustomResourceDefinition", "", name)
		o.Object["spec"] = map[string]any{"group": group}
		return o
	}
	d := newDynamic(crd("clusters.postgresql.cnpg.io", "postgresql.cnpg.io"), crd("certificates.cert-manager.io", "cert-manager.io"))
	if err := (operatorClients{dyn: d}).deleteCRDs(context.Background(), cnpgOperator); err != nil {
		t.Fatal(err)
	}
	left, err := d.Resource(crdGVR).List(context.Background(), metav1.ListOptions{})
	if err != nil || len(left.Items) != 1 || left.Items[0].GetName() != "certificates.cert-manager.io" {
		t.Fatalf("left %v, %v", left, err)
	}
}

// CloudNativePG and ExternalSecret objects go first, while their operators
// run to finalize them; the operators' namespaces go after every other
// namespace, and the platform's last.
func TestTeardownDeletesOperatorObjectsBeforeTheirOperators(t *testing.T) {
	ns := func(n string) *corev1.Namespace { return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: n}} }
	k := fake.NewClientset(ns("default"), ns("kube-system"), ns(Namespace), ns("sbx-demo"), ns("cert-manager"), ns("cnpg-system"), ns("external-secrets"))
	serve(k)
	d := newDynamic(
		object(cnpgClusters, "Cluster", "sbx-demo", "pg"),
		object(esoExternal, "ExternalSecret", "sbx-demo", "db"),
		object(esoClusterStore, "ClusterSecretStore", "", SecretsManagerStore),
	)
	var order []string
	k.PrependReactor("delete", "namespaces", func(a k8stesting.Action) (bool, runtime.Object, error) {
		order = append(order, "namespace "+a.(k8stesting.DeleteAction).GetName())
		return false, nil, nil
	})
	d.PrependReactor("delete", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		order = append(order, "object "+a.GetResource().Resource+" "+a.(k8stesting.DeleteAction).GetName())
		return false, nil, nil
	})
	in := &Installer{Timeout: 2 * time.Second}
	if err := in.teardown(context.Background(), k, operatorClients{disc: k.Discovery(), dyn: d}); err != nil {
		t.Fatal(err)
	}
	at := func(step string) int {
		i := slices.Index(order, step)
		if i < 0 {
			t.Fatalf("no step %q in %q", step, order)
		}
		return i
	}
	for _, obj := range []string{"object clusters pg", "object externalsecrets db", "object clustersecretstores " + SecretsManagerStore} {
		for _, ns := range []string{"namespace sbx-demo", "namespace cnpg-system", "namespace external-secrets"} {
			if at(obj) > at(ns) {
				t.Errorf("%q came after %q: the operator would be gone before it finalizes: %q", obj, ns, order)
			}
		}
	}
	for _, op := range []string{"namespace cnpg-system", "namespace external-secrets"} {
		if at(op) < at("namespace sbx-demo") || at(op) > at("namespace "+Namespace) {
			t.Errorf("%q must come after the sandboxes' namespaces and before the platform's: %q", op, order)
		}
	}
	if order[len(order)-1] != "namespace "+Namespace {
		t.Errorf("last step %q, want the platform namespace", order[len(order)-1])
	}
}

func TestTeardownWithoutOperatorsTouchesNoObjects(t *testing.T) {
	k := fake.NewClientset()
	d := newDynamic()
	d.PrependReactor("delete", "*", func(k8stesting.Action) (bool, runtime.Object, error) {
		t.Error("deleted an object although no operator is installed")
		return false, nil, nil
	})
	in := &Installer{Timeout: 2 * time.Second}
	if err := in.teardown(context.Background(), k, operatorClients{disc: k.Discovery(), dyn: d}); err != nil {
		t.Fatal(err)
	}
}

// A ClusterSecretStore without conditions serves every namespace, so each
// store must carry the listed namespaces, or with none listed a condition
// no namespace meets.
func TestSecretStoresServeOnlyListedNamespaces(t *testing.T) {
	for _, tc := range []struct {
		namespaces []string
		want       string
	}{
		{[]string{"team-a", "team-b"}, `[map[namespaces:[team-a team-b]]]`},
		{nil, `[map[namespaceSelector:map[matchExpressions:[map[key:kubernetes.io/metadata.name operator:DoesNotExist]]]]]`},
	} {
		ops := OperatorsFor(operatorCluster(&v1alpha1.OperatorsSpec{ExternalSecrets: &v1alpha1.ExternalSecretsSpec{Namespaces: tc.namespaces}}))
		out := render(t, Options{Cluster: "dev", Zone: "sbx.example.com", Operators: ops})
		dec := utilyaml.NewYAMLOrJSONDecoder(strings.NewReader(out), 4096)
		stores := 0
		for {
			var u unstructured.Unstructured
			if err := dec.Decode(&u.Object); errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				t.Fatal(err)
			}
			if u.GetKind() != "ClusterSecretStore" {
				continue
			}
			stores++
			got, _, _ := unstructured.NestedSlice(u.Object, "spec", "conditions")
			if fmt.Sprint(got) != tc.want {
				t.Errorf("namespaces %v: %s conditions = %v, want %s", tc.namespaces, u.GetName(), got, tc.want)
			}
		}
		if stores != 2 {
			t.Errorf("namespaces %v: %d stores, want 2", tc.namespaces, stores)
		}
	}
}

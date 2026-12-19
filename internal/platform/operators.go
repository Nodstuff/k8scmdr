package platform

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

// The operator charts this k8scmdr pins; spec.operators.<name>.version
// overrides each. Verified with `helm search repo` on the official repos:
// https://cloudnative-pg.github.io/charts (chart cloudnative-pg 0.29.2,
// CloudNativePG 1.30.2) and https://charts.external-secrets.io (chart
// external-secrets 2.15.0).
const (
	CloudNativePGVersion   = "0.29.2"
	ExternalSecretsVersion = "2.15.0"
)

const (
	cnpgNamespace = "cnpg-system"
	esoNamespace  = "external-secrets"
	// esoServiceAccount is the service account the Terraform module's Pod
	// Identity association names.
	esoServiceAccount = "external-secrets"
	// The stores the platform chart creates for external-secrets.
	SecretsManagerStore = "aws-secrets-manager"
	ParameterStoreStore = "aws-parameter-store"
)

// operator is one opt-in operator.
type operator struct {
	// Field is its name in spec.operators.
	Field     string
	Release   string
	Namespace string
	// Groups are the API groups of the custom resources it serves.
	Groups []string
}

var (
	cnpgOperator = operator{Field: "cloudnativePG", Release: "cnpg", Namespace: cnpgNamespace, Groups: []string{"postgresql.cnpg.io"}}
	esoOperator  = operator{Field: "externalSecrets", Release: "external-secrets", Namespace: esoNamespace,
		Groups: []string{"external-secrets.io", "generators.external-secrets.io"}}
	allOperators = []operator{cnpgOperator, esoOperator}
)

// OperatorForGroup is the spec.operators field that serves custom resources
// of apiVersion's API group, such as "cloudnativePG" for
// postgresql.cnpg.io/v1, or "" for any other group.
func OperatorForGroup(apiVersion string) string {
	gv, err := schema.ParseGroupVersion(apiVersion)
	if err != nil {
		return ""
	}
	for _, op := range allOperators {
		if slices.Contains(op.Groups, gv.Group) {
			return op.Field
		}
	}
	return ""
}

// OperatorsOptions are the operators to install, versions filled in. A nil
// field is an operator that is off.
type OperatorsOptions struct {
	CloudNativePG   *CloudNativePGOptions
	ExternalSecrets *ExternalSecretsOptions
}

// CloudNativePGOptions configure the CloudNativePG operator.
type CloudNativePGOptions struct{ Version string }

// ExternalSecretsOptions configure external-secrets.
type ExternalSecretsOptions struct {
	Version string
	// Region is where the stores look for secrets: the cluster's.
	Region string
	// Namespaces may use the stores; none other can.
	Namespaces []string
}

// OperatorsFor is the operators c's spec asks for, with this k8scmdr's
// versions where it pins none.
func OperatorsFor(c *v1alpha1.Cluster) OperatorsOptions {
	var out OperatorsOptions
	s := c.Spec.Operators
	if s == nil {
		return out
	}
	if s.CloudNativePG != nil {
		out.CloudNativePG = &CloudNativePGOptions{Version: cmpOr(s.CloudNativePG.Version, CloudNativePGVersion)}
	}
	if s.ExternalSecrets != nil {
		region := ""
		if c.Spec.AWS != nil {
			region = c.Spec.AWS.Region
		}
		out.ExternalSecrets = &ExternalSecretsOptions{Version: cmpOr(s.ExternalSecrets.Version, ExternalSecretsVersion), Region: region,
			Namespaces: s.ExternalSecrets.Namespaces}
	}
	return out
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// enabled are the operators on in o.
func (o OperatorsOptions) enabled() []operator {
	var out []operator
	if o.CloudNativePG != nil {
		out = append(out, cnpgOperator)
	}
	if o.ExternalSecrets != nil {
		out = append(out, esoOperator)
	}
	return out
}

// components are the Helm releases of the enabled operators.
func (o OperatorsOptions) components() []Component {
	var out []Component
	if g := o.CloudNativePG; g != nil {
		out = append(out, Component{
			Release:   cnpgOperator.Release,
			Namespace: cnpgOperator.Namespace,
			OwnedOnly: true,
			Chart:     "cloudnative-pg",
			RepoURL:   "https://cloudnative-pg.github.io/charts",
			Version:   g.Version,
		})
	}
	if e := o.ExternalSecrets; e != nil {
		out = append(out, Component{
			Release:   esoOperator.Release,
			Namespace: esoOperator.Namespace,
			OwnedOnly: true,
			Chart:     "external-secrets",
			RepoURL:   "https://charts.external-secrets.io",
			Version:   e.Version,
			Values: map[string]any{
				// The service account the Pod Identity association names.
				"serviceAccount": map[string]any{"name": esoServiceAccount},
			},
		})
	}
	return out
}

// values are the platform chart's operator values.
func (o OperatorsOptions) values() map[string]any {
	es := map[string]any{"enabled": false, "region": "", "namespaces": []any{}}
	if e := o.ExternalSecrets; e != nil {
		ns := make([]any, 0, len(e.Namespaces))
		for _, n := range e.Namespaces {
			ns = append(ns, n)
		}
		es = map[string]any{"enabled": true, "region": e.Region, "namespaces": ns}
	}
	return map[string]any{"externalSecrets": es}
}

func isOn(on []operator, op operator) bool {
	return slices.ContainsFunc(on, func(o operator) bool { return o.Field == op.Field })
}

// removed are the operators on in prev but not in next.
func removed(prev, next OperatorsOptions) []operator {
	on := next.enabled()
	return slices.DeleteFunc(prev.enabled(), func(op operator) bool { return isOn(on, op) })
}

// ErrOperatorInUse refuses to remove an operator whose custom resources
// still exist.
var ErrOperatorInUse = errors.New("operator still in use")

// operatorClients are what the operator steps need from a cluster.
type operatorClients struct {
	disc discovery.DiscoveryInterface
	dyn  dynamic.Interface
}

func clientsFor(kubeconfig string) (operatorClients, kubernetes.Interface, error) {
	cfg, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	if err != nil {
		return operatorClients{}, nil, err
	}
	k, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return operatorClients{}, nil, err
	}
	d, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return operatorClients{}, nil, err
	}
	return operatorClients{disc: k.Discovery(), dyn: d}, k, nil
}

// resource is one custom resource kind an operator serves.
type resource struct {
	gvr        schema.GroupVersionResource
	namespaced bool
}

// resources lists the kinds the cluster serves in op's API groups; none when
// the operator's CRDs are not installed.
func (c operatorClients) resources(op operator) ([]resource, error) {
	_, lists, err := c.disc.ServerGroupsAndResources()
	if err != nil && !discovery.IsGroupDiscoveryFailedError(err) {
		return nil, err
	}
	seen := map[string]bool{}
	var out []resource
	for _, l := range lists {
		gv, err := schema.ParseGroupVersion(l.GroupVersion)
		if err != nil || !slices.Contains(op.Groups, gv.Group) {
			continue
		}
		for _, r := range l.APIResources {
			if strings.Contains(r.Name, "/") || !slices.Contains(r.Verbs, "list") || !slices.Contains(r.Verbs, "delete") {
				continue
			}
			if key := gv.Group + "/" + r.Name; !seen[key] {
				seen[key] = true
				out = append(out, resource{gv.WithResource(r.Name), r.Namespaced})
			}
		}
	}
	return out, nil
}

// objects lists every object of r in the cluster; a kind that has gone
// away is none.
func (c operatorClients) objects(ctx context.Context, r resource) ([]unstructured.Unstructured, error) {
	l, err := c.dyn.Resource(r.gvr).List(ctx, metav1.ListOptions{})
	if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("listing %s: %w", r.gvr.GroupResource(), err)
	}
	return l.Items, nil
}

// ownStore is a ClusterSecretStore the platform chart makes, which goes with
// the operator rather than counting as its use.
func ownStore(r resource, o *unstructured.Unstructured) bool {
	return r.gvr.Resource == "clustersecretstores" && (o.GetName() == SecretsManagerStore || o.GetName() == ParameterStoreStore)
}

func (r resource) ref(o *unstructured.Unstructured) string {
	if o.GetNamespace() == "" {
		return r.gvr.Resource + "/" + o.GetName()
	}
	return r.gvr.Resource + " " + o.GetNamespace() + "/" + o.GetName()
}

// inUse lists the objects of ops's kinds, the platform's own stores aside.
func (c operatorClients) inUse(ctx context.Context, ops []operator) (map[string][]string, error) {
	out := map[string][]string{}
	for _, op := range ops {
		rs, err := c.resources(op)
		if err != nil {
			return nil, err
		}
		for _, r := range rs {
			objs, err := c.objects(ctx, r)
			if err != nil {
				return nil, err
			}
			for i := range objs {
				if !ownStore(r, &objs[i]) {
					out[op.Field] = append(out[op.Field], r.ref(&objs[i]))
				}
			}
		}
		sort.Strings(out[op.Field])
	}
	return out, nil
}

// refuseIfInUse is ErrOperatorInUse when any of ops still has custom
// resources. Removing the operator would orphan CloudNativePG clusters
// (their CRDs outlive the chart, so nothing would reconcile or fail them
// over) and delete every ExternalSecret's synced Secret with the CRDs.
func (c operatorClients) refuseIfInUse(ctx context.Context, ops []operator) error {
	used, err := c.inUse(ctx, ops)
	if err != nil {
		return err
	}
	var msgs []string
	for _, op := range ops {
		if n := used[op.Field]; len(n) > 0 {
			msgs = append(msgs, fmt.Sprintf("spec.operators.%s is removed but %d of its objects remain (%s)", op.Field, len(n), preview(n)))
		}
	}
	if len(msgs) == 0 {
		return nil
	}
	return fmt.Errorf("%w: %s; delete them (or the projects and sandboxes that own them) first", ErrOperatorInUse, strings.Join(msgs, "; "))
}

func preview(names []string) string {
	if len(names) > 5 {
		return strings.Join(names[:5], ", ") + ", …"
	}
	return strings.Join(names, ", ")
}

// CheckOperators refuses, before anything changes, a spec that turns off an
// operator whose custom resources still exist in the cluster behind
// kubeconfig.
func (f ForClusters) CheckOperators(ctx context.Context, prev, next *v1alpha1.Cluster, kubeconfig string) error {
	gone := removed(OperatorsFor(prev), OperatorsFor(next))
	if len(gone) == 0 {
		return nil
	}
	c, _, err := clientsFor(kubeconfig)
	if err != nil {
		return err
	}
	return c.refuseIfInUse(ctx, gone)
}

// removeOperators uninstalls the operators c's spec no longer lists, if
// k8scmdr installed them. It runs after the platform chart no longer renders
// the stores, so external-secrets' CRDs go with nothing left to finalize.
func (f ForClusters) removeOperators(ctx context.Context, kubeconfig string, want OperatorsOptions) error {
	on := want.enabled()
	var gone []operator
	for _, op := range allOperators {
		if !isOn(on, op) {
			gone = append(gone, op)
		}
	}
	c, k, err := clientsFor(kubeconfig)
	if err != nil {
		return err
	}
	in := f.Installer(kubeconfig)
	for _, op := range gone {
		// Only what k8scmdr installed: the same chart under the same name,
		// installed by hand, is someone else's, and so are its objects.
		exists, ours, err := in.Managed(op.Release, op.Namespace)
		if err != nil {
			return fmt.Errorf("%s: %w", op.Release, err)
		}
		if !exists || !ours {
			continue
		}
		if err := c.refuseIfInUse(ctx, []operator{op}); err != nil {
			return err
		}
		fmt.Fprintf(f.log(), "platform: removing %s (spec.operators.%s is off)…\n", op.Release, op.Field)
		if err := in.Uninstall(ctx, op.Release, op.Namespace); err != nil {
			return fmt.Errorf("%s: %w", op.Release, err)
		}
		// CloudNativePG's chart keeps its CRDs on uninstall. With them left,
		// a project's Cluster would be accepted and then never reconciled.
		if err := c.deleteCRDs(ctx, op); err != nil {
			return fmt.Errorf("%s: %w", op.Release, err)
		}
		if err := k.CoreV1().Namespaces().Delete(ctx, op.Namespace, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("deleting namespace %s: %w", op.Namespace, err)
		}
	}
	return nil
}

// deleteCRDs deletes the CRDs in op's groups that are still there.
func (c operatorClients) deleteCRDs(ctx context.Context, op operator) error {
	list, err := c.dyn.Resource(crdGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	for _, crd := range list.Items {
		group, _, _ := unstructured.NestedString(crd.Object, "spec", "group")
		if !slices.Contains(op.Groups, group) {
			continue
		}
		if err := c.dyn.Resource(crdGVR).Delete(ctx, crd.GetName(), metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

// deleteOperatorObjects deletes every custom resource of every operator's
// kinds and waits for them to be gone, while the operators still run to
// finalize them: a CloudNativePG Cluster's pods and volumes, an
// ExternalSecret's finalizer. Deleting the operator's namespace together
// with the objects' would leave them stuck.
func (c operatorClients) deleteOperatorObjects(ctx context.Context, w func(format string, a ...any), timeout time.Duration) error {
	var pending []resource
	for _, op := range allOperators {
		rs, err := c.resources(op)
		if err != nil {
			return err
		}
		for _, r := range rs {
			objs, err := c.objects(ctx, r)
			if err != nil {
				return err
			}
			if len(objs) == 0 {
				continue
			}
			pending = append(pending, r)
			w("teardown: deleting %d %s\n", len(objs), r.gvr.GroupResource())
			for i := range objs {
				err := c.dyn.Resource(r.gvr).Namespace(objs[i].GetNamespace()).Delete(ctx, objs[i].GetName(), metav1.DeleteOptions{})
				if err != nil && !apierrors.IsNotFound(err) {
					return fmt.Errorf("deleting %s: %w", r.ref(&objs[i]), err)
				}
			}
		}
	}
	if len(pending) == 0 {
		return nil
	}
	var left []string
	err := wait.PollUntilContextTimeout(ctx, 3*time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		left = left[:0]
		for _, r := range pending {
			objs, err := c.objects(ctx, r)
			if err != nil {
				return false, nil
			}
			for i := range objs {
				left = append(left, r.ref(&objs[i]))
			}
		}
		return len(left) == 0, nil
	})
	if err != nil {
		return fmt.Errorf("operator objects still present after %s: %s", timeout, preview(left))
	}
	return nil
}

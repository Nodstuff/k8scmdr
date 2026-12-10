package project

import (
	"fmt"
	"regexp"
	"sort"

	"github.com/Nodstuff/k8scmdr/internal/platform"
)

// Problem is something in a render that stops it running as a namespace
// sandbox.
type Problem struct {
	Object Object
	Reason string
}

func (p Problem) String() string {
	src := p.Object.Source
	if src == "" {
		src = "?"
	}
	return fmt.Sprintf("%s %s (%s): %s", p.Object.Kind, p.Object.Name, src, p.Reason)
}

// Scope says whether a kind is namespaced. known is false when the scope
// cannot be told, such as a custom resource the cluster does not serve.
type Scope func(apiVersion, kind string) (namespaced, known bool)

// clusterScoped are built-in and common add-on kinds that are not namespaced.
var clusterScoped = map[string]bool{
	"APIService": true, "CertificateSigningRequest": true, "ClusterRole": true,
	"ClusterRoleBinding": true, "ClusterTrustBundle": true, "CSIDriver": true, "CSINode": true,
	"CustomResourceDefinition": true, "DeviceClass": true, "FlowSchema": true,
	"GatewayClass": true, "IngressClass": true, "MutatingAdmissionPolicy": true,
	"MutatingAdmissionPolicyBinding": true, "MutatingWebhookConfiguration": true,
	"Namespace": true, "Node": true, "PersistentVolume": true, "PodSecurityPolicy": true,
	"PriorityClass": true, "PriorityLevelConfiguration": true, "ResourceSlice": true,
	"RuntimeClass": true, "StorageClass": true, "ValidatingAdmissionPolicy": true,
	"ValidatingAdmissionPolicyBinding": true, "ValidatingWebhookConfiguration": true,
	"VolumeAttachment": true, "VolumeSnapshotClass": true,
}

// clusterPrefix catches add-on kinds such as ClusterIssuer,
// ClusterSecretStore and ClusterExternalSecret.
var clusterPrefix = regexp.MustCompile(`^Cluster[A-Z]`)

// StaticScope knows built-in kinds and treats Cluster<Something> as cluster
// scoped. Everything else is assumed namespaced.
func StaticScope(_, kind string) (bool, bool) {
	if clusterScoped[kind] || clusterPrefix.MatchString(kind) {
		return false, true
	}
	return true, true
}

// unserved says why the cluster lacks o's kind, naming the Cluster spec field
// that installs its operator when k8scmdr has one.
func unserved(o Object) string {
	msg := fmt.Sprintf("the cluster does not serve %s %s", o.APIVersion, o.Kind)
	if f := platform.OperatorForGroup(o.APIVersion); f != "" {
		return fmt.Sprintf("%s; set spec.operators.%s on the cluster and run `k8scmdr cluster up`", msg, f)
	}
	return msg + "; its operator or CRD is missing"
}

// Check lists what stops r running in namespace ns next to other sandboxes:
// cluster-scoped objects the Project does not list in spec.clusterScoped, objects aimed at another namespace, CRDs in crds/,
// and, when scope comes from a live cluster, kinds it does not serve.
func Check(r *Rendered, ns string, scope Scope) []Problem {
	if scope == nil {
		scope = StaticScope
	}
	var out []Problem
	for _, d := range r.UnusedDrops {
		out = append(out, Problem{
			Object: Object{Kind: d.Kind, Name: d.Name, Source: "drop"},
			Reason: "drop rule matched nothing; the chart has changed or the rule is wrong",
		})
	}
	for _, c := range r.CRDs {
		out = append(out, Problem{
			Object: Object{Kind: "CustomResourceDefinition", Name: c, Source: c},
			Reason: "crds/ files are installed cluster-wide; install them once per cluster instead",
		})
	}
	for _, o := range r.Objects {
		namespaced, known := scope(o.APIVersion, o.Kind)
		switch {
		case !known:
			out = append(out, Problem{o, unserved(o)})
		case !namespaced && r.Allowed(o.Kind, o.Name):
			// The Project says it may create this one.
		case !namespaced:
			out = append(out, Problem{o, "cluster-scoped: two sandboxes would fight over it; turn it off and rely on the cluster's copy (or, if the Project owns it, list it under spec.clusterScoped)"})
		case o.Namespace != "" && o.Namespace != ns:
			out = append(out, Problem{o, fmt.Sprintf("writes to namespace %s, outside the sandbox", o.Namespace)})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Object.Kind < out[j].Object.Kind })
	return out
}

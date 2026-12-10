// Package v1alpha1 holds the k8scmdr spec types: Sandbox, Project and Cluster.
//
// The same types are read by the CLI from YAML files today and will be served
// as CRDs by an in-cluster operator later, so validation lives in kubebuilder
// markers and CEL rules on the types, not in CLI code.
//
// +kubebuilder:object:generate=true
// +groupName=k8scmdr.dev
package v1alpha1

import (
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// Group is a placeholder API group until the real domain is chosen. Change it
// here and in the +groupName marker above, then run `make generate`.
const Group = "k8scmdr.dev"

// GroupVersion is the API group and version of every type in this package.
var GroupVersion = schema.GroupVersion{Group: Group, Version: "v1alpha1"}

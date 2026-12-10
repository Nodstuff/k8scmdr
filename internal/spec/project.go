package spec

import (
	"fmt"
	"maps"
	"slices"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

// ValidateProject checks what the CRD's CEL rules cannot say about a
// Project: that exactly one of chart and kustomize is set, and that a
// kustomize Project uses nothing that only exists as Helm values. It returns
// one message per problem.
func ValidateProject(p *v1alpha1.Project) []string {
	var errs []string
	s := &p.Spec
	switch {
	case s.Chart != nil && s.Kustomize != nil:
		errs = append(errs, "spec: set exactly one of chart and kustomize, not both")
	case s.Chart == nil && s.Kustomize == nil:
		errs = append(errs, "spec: set exactly one of chart and kustomize; neither is set")
	}
	if s.Kustomize == nil {
		return errs
	}
	if s.Kustomize.Source.OCI != nil {
		errs = append(errs, "spec.kustomize.source: a kustomization can't come from oci; use path or git")
	}
	const why = "kustomize Projects have no Helm values, so it can't be used (secrets and drop do work)"
	if len(s.ValuesFiles) > 0 {
		errs = append(errs, "spec.valuesFiles: "+why)
	}
	check := func(where string, w v1alpha1.Wiring) {
		if w.Values != nil && len(w.Values.Raw) > 0 {
			errs = append(errs, where+".values: "+why)
		}
		if len(w.Enable) > 0 {
			errs = append(errs, where+".enable: "+why)
		}
	}
	if s.Always != nil {
		check("spec.always", *s.Always)
	}
	for _, name := range slices.Sorted(maps.Keys(s.Core)) {
		c := s.Core[name]
		for mode, w := range map[string]*v1alpha1.Wiring{"tenant": c.Tenant, "main": c.Main, "own": c.Own} {
			if w != nil {
				check(fmt.Sprintf("spec.core.%s.%s", name, mode), *w)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(s.Addons)) {
		check("spec.addons."+name, s.Addons[name].Wiring)
	}
	slices.Sort(errs)
	return errs
}

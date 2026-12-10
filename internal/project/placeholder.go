package project

import (
	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/core"
)

// Placeholders fills d's tenants and images with stand-in values, so a
// Project can be rendered and checked before any tenant exists. Each tenant
// gets every key its provider returns, as PLACEHOLDER-<service>-<key>.
func Placeholders(d Data, proj *Entry, s *v1alpha1.Sandbox) (Data, error) {
	d.Tenant = map[string]map[string]string{}
	d.Images = map[string]Image{}
	if proj != nil {
		for name, c := range proj.Project.Spec.Core {
			provider := c.Provider
			if provider == "" {
				provider = name
			}
			t := map[string]string{"secret": TenantSecret(name)}
			if p, ok := core.Lookup(provider); ok {
				for _, k := range p.Keys() {
					t[k] = "PLACEHOLDER-" + name + "-" + k
				}
			}
			d.Tenant[name] = t
		}
	}
	for _, b := range s.Spec.Build {
		d.Images[b.Name] = Image{Repository: d.Registry + "/" + s.Name + "/" + b.Name, Tag: "render"}
	}
	return d, nil
}

package project

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/core"
)

// TenantNeeds is what a sandbox asks of the cluster's core: one tenant,
// on the providers of the core services it runs in tenant mode.
type TenantNeeds struct {
	Tenant core.Tenant
	// Services maps each core service in tenant mode (a key of the
	// Project's core map) to its provider.
	Services map[string]string
}

// Needs works out the tenant a sandbox needs. Each provider reads its own
// options, rendered like values first.
func Needs(e *Entry, s *v1alpha1.Sandbox, d Data) (TenantNeeds, error) {
	n := TenantNeeds{Tenant: core.Tenant{Name: s.Name, Providers: []string{}}, Services: map[string]string{}}
	if e == nil {
		return n, nil
	}
	proj := e.Project
	for _, name := range slices.Sorted(maps.Keys(proj.Spec.Core)) {
		c := proj.Spec.Core[name]
		mode := s.Spec.Core[name].Mode
		if mode == "" {
			mode = defaultMode(c)
		}
		if mode != v1alpha1.CoreModeTenant {
			continue
		}
		provider := c.Provider
		if provider == "" {
			provider = name
		}
		if _, ok := core.Lookup(provider); !ok {
			return n, fmt.Errorf("core.%s: no core provider %q", name, provider)
		}
		n.Services[name] = provider
		n.Tenant.Providers = append(n.Tenant.Providers, provider)
		var opts map[string]any
		if c.Options != nil && len(c.Options.Raw) > 0 {
			if err := json.Unmarshal(c.Options.Raw, &opts); err != nil {
				return n, fmt.Errorf("core.%s.options: %w", name, err)
			}
		}
		// Options are templated like values ({{ .Host "app" }} and so on).
		r, err := renderStrings(opts, d)
		if err != nil {
			return n, fmt.Errorf("core.%s.options: %w", name, err)
		}
		opts, _ = r.(map[string]any)
		p, _ := core.Lookup(provider)
		if err := p.TenantOptions(&n.Tenant, opts); err != nil {
			return n, fmt.Errorf("core.%s: %w", name, err)
		}
	}
	return n, nil
}

// TenantData maps a tenant record onto the services that use it, for
// Data.Tenant: each gets its provider's keys plus secret, the Secret in the
// sandbox namespace that holds them.
func (n TenantNeeds) TenantData(rec core.Record) map[string]map[string]string {
	out := map[string]map[string]string{}
	for svc, provider := range n.Services {
		t := rec.For(provider)
		t["secret"] = TenantSecret(svc)
		out[svc] = t
	}
	return out
}

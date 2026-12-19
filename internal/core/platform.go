package core

import (
	"context"
	"fmt"
	"slices"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/platform"
)

// Platform installs the fixed platform layer and then the cluster's core
// services. Teardown is the platform's: deleting the namespaces takes the
// core and its volumes with them.
type Platform struct {
	platform.ForClusters
}

// Install installs the platform, then the core.
func (p Platform) Install(ctx context.Context, c *v1alpha1.Cluster, kubeconfig string) error {
	if err := p.ForClusters.Install(ctx, c, kubeconfig); err != nil {
		return err
	}
	e, err := NewEnv(c, kubeconfig, p.Installer(kubeconfig), p.Log)
	if err != nil {
		return err
	}
	defer e.Close()
	if err := needsGateway(ctx, e); err != nil {
		return err
	}
	return Install(ctx, e)
}

// CheckRemovals refuses, before anything changes, a spec that turns off an
// operator whose objects remain, or drops a core service a tenant uses.
func (p Platform) CheckRemovals(ctx context.Context, prev, next *v1alpha1.Cluster, kubeconfig string) error {
	if err := p.CheckOperators(ctx, prev, next, kubeconfig); err != nil {
		return err
	}
	gone, err := Removed(prev, next)
	if err != nil || len(gone) == 0 {
		return err
	}
	e, err := NewEnv(next, kubeconfig, nil, nil)
	if err != nil {
		return err
	}
	return RefuseIfTenants(ctx, e.Kube, gone)
}

// needsGateway refuses core that is served through the gateway (Dex's
// issuer) on a cluster that has none yet: the spec must choose one.
func needsGateway(ctx context.Context, e *Env) error {
	names, err := enabled(e.Cluster)
	if err != nil || !slices.Contains(names, "dex") {
		return err
	}
	impl, err := platform.InstalledGateway(ctx, e.Kube)
	if err != nil || impl != "" {
		return err
	}
	return fmt.Errorf("spec.core.dex serves Dex through the gateway, and the cluster has none yet: set spec.gateway.implementation (%s or %s)", v1alpha1.GatewayPortus, v1alpha1.GatewayEnvoy)
}

package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/cluster"
	"github.com/Nodstuff/k8scmdr/internal/config"
	"github.com/Nodstuff/k8scmdr/internal/platform"
	"github.com/Nodstuff/k8scmdr/internal/project"
	"github.com/Nodstuff/k8scmdr/internal/sandbox"
)

var gatewayNames = []string{string(v1alpha1.GatewayPortus), string(v1alpha1.GatewayEnvoy)}

// gatewayInstaller is the platform installer, with the ACME settings the
// platform chart needs when the gateway's install re-applies it.
func gatewayInstaller(log io.Writer) (platform.ForClusters, error) {
	cfg, err := config.Load()
	if err != nil {
		return platform.ForClusters{}, err
	}
	cacheDir, err := config.CacheDir()
	if err != nil {
		return platform.ForClusters{}, err
	}
	return platform.ForClusters{CacheDir: cacheDir, Log: log, ACMEEmail: cfg.ACME.Email, ACMEStaging: cfg.ACME.Staging}, nil
}

// wantGateway is the gateway a sandbox of proj asks for: the Project's, else
// the one chosen for it ("" for no preference).
func wantGateway(proj *project.Entry, chosen string) (v1alpha1.GatewayImplementation, error) {
	var named v1alpha1.GatewayImplementation
	if proj != nil && proj.Project != nil {
		named = proj.Project.Spec.Gateway
	}
	c := v1alpha1.GatewayImplementation(chosen)
	if c != "" && !slices.Contains(gatewayNames, chosen) {
		return "", fmt.Errorf("--gateway: %q is not one of %s", chosen, strings.Join(gatewayNames, ", "))
	}
	if named != "" && c != "" && named != c {
		return "", fmt.Errorf("project %s is deployed with %s, not %s", proj.Project.Name, named, c)
	}
	if named != "" {
		return named, nil
	}
	return c, nil
}

// ensureGateway gives e's cluster the gateway a sandbox of proj needs,
// installing it if the cluster has none yet. A fresh gateway brings new
// kinds (HTTPRoute), so it rediscovers the API.
func ensureGateway(ctx context.Context, e *sandbox.Env, proj *project.Entry, chosen string) error {
	want, err := wantGateway(proj, chosen)
	if err != nil {
		return err
	}
	f, err := gatewayInstaller(e.Log)
	if err != nil {
		return err
	}
	c := e.Core.Cluster
	if err := cluster.CheckVersion(c, buildVersion()); err != nil {
		return err
	}
	impl, installed, err := f.EnsureGateway(ctx, c, e.Core.Helm.Kubeconfig, want)
	if err != nil {
		return fmt.Errorf("cluster %s: %w", c.Name, err)
	}
	if !installed {
		return nil
	}
	fmt.Fprintf(e.Log, "✓ gateway %s installed on %s\n", impl, c.Name)
	scope, err := discoveryScope(e.Core.Config)
	if err != nil {
		return fmt.Errorf("discovering %s's API: %w", c.Name, err)
	}
	e.Scope = scope
	return nil
}

func clusterGatewayCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "gateway NAME [" + strings.Join(gatewayNames, "|") + "]",
		Short: "Show the cluster's gateway, or install one on a cluster that has none",
		Long: `A cluster starts with no gateway; the first sandbox deployed installs the
one its Project names, else Portus. This installs one before that, or shows
which one the cluster runs. A cluster runs one: it refuses the other.`,
		Example: "  k8scmdr cluster gateway dev          # which one it runs\n" +
			"  k8scmdr cluster gateway dev envoy    # install Envoy Gateway now",
		Args:      cobra.RangeArgs(1, 2),
		ValidArgs: gatewayNames,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			log := cmd.ErrOrStderr()
			ce, err := coreEnv(ctx, args[0], log)
			if err != nil {
				return err
			}
			defer ce.Close()
			if len(args) == 1 {
				impl, err := platform.InstalledGateway(ctx, ce.Kube)
				if err != nil {
					return err
				}
				if impl == "" {
					impl = "none yet: the first sandbox installs one"
				}
				fmt.Fprintln(cmd.OutOrStdout(), impl)
				return nil
			}
			if !slices.Contains(gatewayNames, args[1]) {
				return fmt.Errorf("%q is not one of %s", args[1], strings.Join(gatewayNames, ", "))
			}
			f, err := gatewayInstaller(log)
			if err != nil {
				return err
			}
			if err := cluster.CheckVersion(ce.Cluster, buildVersion()); err != nil {
				return err
			}
			impl, installed, err := f.EnsureGateway(ctx, ce.Cluster, ce.Helm.Kubeconfig, v1alpha1.GatewayImplementation(args[1]))
			if err != nil {
				return err
			}
			if installed {
				fmt.Fprintf(cmd.OutOrStdout(), "%s now runs %s\n", args[0], impl)
			} else {
				fmt.Fprintf(cmd.OutOrStdout(), "%s already runs %s\n", args[0], impl)
			}
			return nil
		},
	}
}

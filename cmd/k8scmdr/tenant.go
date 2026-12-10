package main

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/Nodstuff/k8scmdr/internal/config"
	"github.com/Nodstuff/k8scmdr/internal/core"
	"github.com/Nodstuff/k8scmdr/internal/platform"
)

func newTenant() *cobra.Command {
	var clusterName string
	cmd := &cobra.Command{
		Use:   "tenant",
		Short: "Create and delete tenants on a cluster's shared core services",
		Long: "A tenant is one sandbox's share of the core: a Postgres database, a NATS\n" +
			"account and a Dex client, on whichever of those the cluster runs\n" +
			"(spec.core). Sandboxes get one automatically; these commands are for\n" +
			"trying the core by hand.",
	}
	cmd.PersistentFlags().StringVarP(&clusterName, "cluster", "c", "", "cluster the tenant lives on")
	_ = cmd.MarkPersistentFlagRequired("cluster")

	var extensions, redirects []string
	create := &cobra.Command{
		Use:   "create NAME",
		Short: "Create a tenant, or bring an existing one up to date, and print its connection details",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := coreEnv(cmd.Context(), clusterName, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			defer e.Close()
			rec, err := core.CreateTenant(cmd.Context(), e, core.Tenant{Name: args[0], Extensions: extensions, RedirectURIs: redirects})
			if err != nil {
				return err
			}
			printRecord(cmd.OutOrStdout(), args[0], rec)
			return nil
		},
	}
	create.Flags().StringSliceVar(&extensions, "pg-extension", nil, "Postgres extension to create in the tenant's database, such as vector")
	create.Flags().StringSliceVar(&redirects, "redirect-uri", nil, "OIDC redirect URI for the tenant's Dex client (default http://NAME.<cluster>.<zone>/callback)")

	get := &cobra.Command{
		Use:   "get NAME",
		Short: "Print a tenant's connection details",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := coreEnv(cmd.Context(), clusterName, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			defer e.Close()
			rec, err := core.GetTenant(cmd.Context(), e, args[0])
			if err != nil {
				return err
			}
			printRecord(cmd.OutOrStdout(), args[0], rec)
			return nil
		},
	}

	del := &cobra.Command{
		Use:   "delete NAME",
		Short: "Delete a tenant and all its data from every core service",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := coreEnv(cmd.Context(), clusterName, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			defer e.Close()
			if err := core.DeleteTenant(cmd.Context(), e, args[0]); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "✓ tenant %s deleted\n", args[0])
			return nil
		},
	}

	ls := &cobra.Command{
		Use:   "ls",
		Short: "List a cluster's tenants",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			e, err := coreEnv(cmd.Context(), clusterName, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			defer e.Close()
			names, err := core.ListTenants(cmd.Context(), e)
			if err != nil {
				return err
			}
			if len(names) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No tenants.")
			}
			for _, n := range names {
				fmt.Fprintln(cmd.OutOrStdout(), n)
			}
			return nil
		},
	}
	cmd.AddCommand(create, get, del, ls)
	return cmd
}

func coreEnv(ctx context.Context, name string, log io.Writer) (*core.Env, error) {
	m, err := newManager(ctx, log)
	if err != nil {
		return nil, err
	}
	c, err := m.Store.Get(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("cluster %s: %w", name, err)
	}
	kc, err := kubeconfigPath(name)
	if err != nil {
		return nil, err
	}
	cacheDir, err := config.CacheDir()
	if err != nil {
		return nil, err
	}
	helm := platform.ForClusters{CacheDir: cacheDir, Log: log}.Installer(kc)
	return core.NewEnv(c, kc, helm, log)
}

// printRecord prints details grouped by provider. They are the in-cluster
// addresses a sandbox's pods use.
func printRecord(w io.Writer, name string, rec core.Record) {
	byProvider := map[string][]string{}
	for k := range rec {
		p, key, _ := strings.Cut(k, ".")
		byProvider[p] = append(byProvider[p], key)
	}
	providers := make([]string, 0, len(byProvider))
	for p := range byProvider {
		providers = append(providers, p)
	}
	sort.Strings(providers)
	fmt.Fprintf(w, "Tenant %s (in-cluster addresses):\n", name)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, p := range providers {
		keys := byProvider[p]
		sort.Strings(keys)
		fmt.Fprintf(tw, "\n  %s\n", p)
		for _, k := range keys {
			fmt.Fprintf(tw, "    %s\t%s\n", k, rec[p+"."+k])
		}
	}
	tw.Flush()
}

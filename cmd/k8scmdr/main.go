// Command k8scmdr creates disposable Kubernetes sandboxes. Run it with no
// arguments for the TUI, or use the subcommands.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/spf13/cobra"
	"k8s.io/client-go/kubernetes"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/kube"

	"github.com/Nodstuff/k8scmdr/internal/platform"
	"github.com/Nodstuff/k8scmdr/internal/spec"
	"github.com/Nodstuff/k8scmdr/internal/tui"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if err := newRoot().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func newRoot() *cobra.Command {
	root := &cobra.Command{
		Use:           "k8scmdr",
		Short:         "Disposable Kubernetes sandboxes for any Helm chart",
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return tui.Run(version, tuiBackend())
		},
	}
	root.AddCommand(newValidate(), newVersion(), newCluster(), newTenant(), newRender(), newProject(), newVPN(),
		newUp(), newDeploy(), newDown(), newLs(), newStatus(), newLogs(), newExtend())
	return root
}

func newVersion() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the version",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			fmt.Fprintln(cmd.OutOrStdout(), version)
		},
	}
}

func newValidate() *cobra.Command {
	var files []string
	cmd := &cobra.Command{
		Use:   "validate -f FILE [-f FILE...]",
		Short: "Check Sandbox, Project and Cluster files against the spec",
		Long: "Applies defaults and checks each document against the same schema and CEL\n" +
			"rules the k8scmdr API server will enforce. Use -f - to read stdin.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if len(files) == 0 {
				return errors.New("give at least one file with -f")
			}
			failed := false
			for _, f := range files {
				if !validateFile(cmd.OutOrStdout(), cmd.ErrOrStderr(), cmd.InOrStdin(), f) {
					failed = true
				}
			}
			if failed {
				return errors.New("validation failed")
			}
			return nil
		},
	}
	cmd.Flags().StringArrayVarP(&files, "file", "f", nil, "file to check (repeatable, - for stdin)")
	return cmd
}

// validateFile prints one line per valid document and the errors for each
// invalid one, and reports whether the whole file is valid.
func validateFile(stdout, stderr io.Writer, stdin io.Reader, name string) bool {
	var r io.Reader = stdin
	if name != "-" {
		f, err := os.Open(name)
		if err != nil {
			fmt.Fprintf(stderr, "✗ %s: %v\n", name, err)
			return false
		}
		defer f.Close()
		r = f
	}
	docs, err := spec.Parse(r)
	for _, d := range docs {
		fmt.Fprintf(stdout, "✓ %s: %s %q\n", name, d.Kind, d.Name)
	}
	if err != nil {
		fmt.Fprintf(stderr, "✗ %s: %v\n", name, err)
		return false
	}
	if len(docs) == 0 {
		fmt.Fprintf(stderr, "✗ %s: no documents\n", name)
		return false
	}
	return true
}

// listClusterRows feeds the TUI's Clusters pane from the state bucket.
func listClusterRows(ctx context.Context) ([]tui.ClusterRow, error) {
	m, err := newManager(ctx, io.Discard)
	if err != nil {
		return nil, err
	}
	list, err := m.List(ctx)
	if err != nil {
		return nil, err
	}
	rows := make([]tui.ClusterRow, 0, len(list))
	for _, c := range list {
		rows = append(rows, tui.ClusterRow{
			Name: c.Name, Provider: string(c.Spec.Provider), Region: region(c),
			Phase: string(c.Status.Phase), Owner: c.Spec.Owner,
			Gateway: installedGateway(ctx, c),
		})
	}
	return rows, nil
}

// installedGateway is the gateway a ready cluster runs, or "" when it has
// none yet or cannot be reached.
func installedGateway(ctx context.Context, c *v1alpha1.Cluster) string {
	if c.Status.Phase != "Ready" {
		return ""
	}
	kc, err := kubeconfigPath(c.Name)
	if err != nil {
		return ""
	}
	rc, err := kube.RESTConfig(kc)
	if err != nil {
		return ""
	}
	rc.Timeout = 10 * time.Second
	k, err := kubernetes.NewForConfig(rc)
	if err != nil {
		return ""
	}
	impl, _ := platform.InstalledGateway(ctx, k)
	return string(impl)
}

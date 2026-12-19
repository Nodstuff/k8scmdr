// Command k8scmdr creates disposable Kubernetes sandboxes. Run it with no
// arguments for the TUI, or use the subcommands.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/mod/semver"
	"k8s.io/client-go/kubernetes"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/kube"

	"github.com/Nodstuff/k8scmdr/internal/platform"
	"github.com/Nodstuff/k8scmdr/internal/spec"
	"github.com/Nodstuff/k8scmdr/internal/state"
	"github.com/Nodstuff/k8scmdr/internal/tui"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	// Ctrl-C or SIGTERM cancels the context, so Terraform gets an interrupt
	// and finishes writing its state and releasing its lock, and k8scmdr
	// records why it stopped. A second Ctrl-C kills it at once.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	go func() {
		<-ctx.Done()
		stop()
	}()
	err := newRoot().ExecuteContext(ctx)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// buildVersion is this binary's version: the release's, else the one Go
// stamps from the git checkout it was built in (such as
// v0.1.10-0.20261219120000-abcdef123456), else "dev".
func buildVersion() string {
	if version != "dev" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && semver.IsValid(bi.Main.Version) {
		return bi.Main.Version
	}
	return version
}

func newRoot() *cobra.Command {
	root := &cobra.Command{
		Use:   "k8scmdr",
		Short: "Disposable Kubernetes sandboxes for any Helm chart",
		Long: "Disposable Kubernetes sandboxes for any Helm chart.\n\n" +
			"With no command, k8scmdr opens a terminal UI listing every sandbox on every\n" +
			"cluster, where n makes a new one. The commands below do the same from a\n" +
			"shell or CI. Start with `k8scmdr cluster up` for a cluster of your own, or\n" +
			"`k8scmdr vpn join NAME --config FILE` for one someone else runs.",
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
		Use:     "version",
		Short:   "Print the version",
		Long:    "Prints the version of this k8scmdr binary, such as 0.1.7.",
		Example: "  k8scmdr version",
		Args:    cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			fmt.Fprintln(cmd.OutOrStdout(), buildVersion())
		},
	}
}

func newValidate() *cobra.Command {
	var files []string
	cmd := &cobra.Command{
		Use:   "validate -f FILE [-f FILE...]",
		Short: "Check Sandbox, Project and Cluster files against the spec",
		Long: "Applies defaults and checks each document against the same schema and CEL\n" +
			"rules k8scmdr enforces, and reports every problem with its field. It needs no\n" +
			"cluster or network. Use -f - to read stdin.",
		Example: "  k8scmdr validate -f dev.yaml -f projects/myapp/project.yaml",
		Args:    cobra.NoArgs,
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
	r := stdin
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
	return clusterRows(ctx, list, err)
}

// clusterRows are the TUI's rows for the records List returned. Records it
// could not read are named in the error that comes with the rest.
func clusterRows(ctx context.Context, list []*v1alpha1.Cluster, err error) ([]tui.ClusterRow, error) {
	var u *state.UnreadableError
	if errors.As(err, &u) {
		err = fmt.Errorf("cannot read the records %s; `k8scmdr cluster ls` says why", strings.Join(u.Keys(), ", "))
	} else if err != nil {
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
	return rows, err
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

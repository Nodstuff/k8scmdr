// Command k8scmdr-reaper runs in a cluster and deletes sandboxes whose ttl
// has passed: their routes, release, tenants on the core, then namespace.
// `cluster up` installs it; it is not meant to be run by hand.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/Nodstuff/k8scmdr/internal/core"
	"github.com/Nodstuff/k8scmdr/internal/platform"
	"github.com/Nodstuff/k8scmdr/internal/reaper"
	"github.com/Nodstuff/k8scmdr/internal/sandbox"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "k8scmdr-reaper:", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return err
	}
	k, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return err
	}
	c, err := reaper.LoadCluster(ctx, k, platform.Namespace)
	if err != nil {
		return err
	}
	// An empty kubeconfig path makes Helm use the pod's service account.
	helm := &platform.Installer{CacheDir: os.TempDir(), Log: os.Stdout}
	e := &core.Env{Cluster: c, Kube: k, Config: cfg, Helm: helm, Log: os.Stdout, InCluster: true}
	reaper.Run(ctx, &sandbox.Env{Core: e, Log: os.Stdout})
	return nil
}

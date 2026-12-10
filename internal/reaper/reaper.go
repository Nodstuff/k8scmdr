// Package reaper deletes sandboxes whose time is up. It runs in the cluster,
// as the k8scmdr-reaper Deployment, so sandboxes expire with every laptop
// closed.
package reaper

import (
	"context"
	"fmt"
	"io"
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/yaml"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/platform"
	"github.com/Nodstuff/k8scmdr/internal/sandbox"
)

const (
	// Interval is how often the reaper looks for expired sandboxes.
	Interval = 30 * time.Second
	// DownTimeout bounds one sandbox's teardown, so one stuck namespace
	// does not hold up the rest.
	DownTimeout = 10 * time.Minute
)

// Due returns the sandboxes among nss whose expiry is at or before now,
// oldest expiry first. Sandboxes with no expiry never expire.
func Due(nss []corev1.Namespace, now time.Time) []string {
	type due struct {
		name string
		at   time.Time
	}
	var ds []due
	for i := range nss {
		name := nss[i].Labels[sandbox.LabelSandbox]
		at := sandbox.ExpiresAt(&nss[i])
		if name == "" || at.IsZero() || at.After(now) {
			continue
		}
		ds = append(ds, due{name, at})
	}
	sort.Slice(ds, func(i, j int) bool { return ds[i].at.Before(ds[j].at) })
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = d.name
	}
	return out
}

// Sweep tears down every expired sandbox, one at a time. It returns the
// first error after trying them all.
func Sweep(ctx context.Context, e *sandbox.Env, now time.Time) error {
	nss, err := e.Core.Kube.CoreV1().Namespaces().List(ctx, metav1.ListOptions{LabelSelector: sandbox.LabelSandbox})
	if err != nil {
		return err
	}
	var first error
	for _, name := range Due(nss.Items, now) {
		logf(e.Log, "sandbox %s expired; tearing it down", name)
		dctx, cancel := context.WithTimeout(ctx, DownTimeout)
		err := sandbox.Down(dctx, e, name)
		cancel()
		if err != nil {
			logf(e.Log, "sandbox %s: %v", name, err)
			if first == nil {
				first = fmt.Errorf("sandbox %s: %w", name, err)
			}
			continue
		}
		logf(e.Log, "sandbox %s is gone", name)
	}
	return first
}

// Run sweeps every Interval until ctx ends.
func Run(ctx context.Context, e *sandbox.Env) {
	logf(e.Log, "reaping expired sandboxes every %s", Interval)
	for {
		if err := Sweep(ctx, e, time.Now()); err != nil {
			logf(e.Log, "sweep: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(Interval):
		}
	}
}

// LoadCluster reads the Cluster record from the reaper's ConfigMap.
func LoadCluster(ctx context.Context, k kubernetes.Interface, ns string) (*v1alpha1.Cluster, error) {
	cm, err := k.CoreV1().ConfigMaps(ns).Get(ctx, platform.ReaperConfigMap, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	var c v1alpha1.Cluster
	if err := yaml.UnmarshalStrict([]byte(cm.Data[platform.ReaperClusterKey]), &c); err != nil {
		return nil, fmt.Errorf("configmap %s/%s: %w", ns, platform.ReaperConfigMap, err)
	}
	return &c, nil
}

func logf(w io.Writer, format string, args ...any) {
	fmt.Fprintf(w, time.Now().UTC().Format(time.RFC3339)+" "+format+"\n", args...)
}

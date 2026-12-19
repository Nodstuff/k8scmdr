// Package reaper deletes sandboxes whose time is up. It runs in the cluster,
// as the k8scmdr-reaper Deployment, so sandboxes expire with every laptop
// closed.
package reaper

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/yaml"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/platform"
	"github.com/Nodstuff/k8scmdr/internal/project"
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
		// Only a sandbox's own namespace expires it, not one that merely
		// carries its label.
		if name == "" || nss[i].Name != project.Namespace(name) || at.IsZero() || at.After(now) {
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
	reportOrphans(e, nss.Items)
	for _, name := range Due(nss.Items, now) {
		// Each teardown can take minutes, so the list may be stale by now.
		if due, err := stillDue(ctx, e, name, now); err != nil || !due {
			if err != nil {
				logf(e.Log, "sandbox %s: checking its expiry again: %v; leaving it this sweep", name, err)
				if first == nil {
					first = fmt.Errorf("sandbox %s: %w", name, err)
				}
			} else {
				logf(e.Log, "sandbox %s was extended or redeployed; leaving it", name)
			}
			continue
		}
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

// stillDue re-reads a sandbox's namespace and says whether it is still due
// at now. A namespace already gone is not.
func stillDue(ctx context.Context, e *sandbox.Env, name string, now time.Time) (bool, error) {
	ns, err := e.Core.Kube.CoreV1().Namespaces().Get(ctx, project.Namespace(name), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return len(Due([]corev1.Namespace{*ns}, now)) == 1, nil
}

// reported are the orphans last logged, so a namespace is reported when it
// appears, not every sweep.
var reported string

// reportOrphans logs namespaces labelled for a sandbox that does not exist.
// The reaper never deletes them: the label alone does not prove the sandbox
// ever owned them.
func reportOrphans(e *sandbox.Env, nss []corev1.Namespace) {
	orphans := sandbox.OrphansOf(nss)
	names := make([]string, len(orphans))
	for i, o := range orphans {
		names[i] = o.Name
	}
	if key := strings.Join(names, ","); key != reported {
		reported = key
		for _, o := range orphans {
			logf(e.Log, "namespace %s is labelled for a sandbox that does not exist; leaving it", o.Name)
		}
	}
}

// Run sweeps every Interval until ctx ends, and keeps the gateway's copy
// of the client-certificate CAs current.
func Run(ctx context.Context, e *sandbox.Env) {
	logf(e.Log, "reaping expired sandboxes every %s", Interval)
	var caErr string
	for {
		if err := Sweep(ctx, e, time.Now()); err != nil {
			logf(e.Log, "sweep: %v", err)
		}
		caErr = SyncClientCA(ctx, e, caErr)
		select {
		case <-ctx.Done():
			return
		case <-time.After(Interval):
		}
	}
}

// SyncClientCA copies the cluster's client-certificate trust bundles to the
// gateway's ConfigMap, so a rotated CA reaches it. last is the error last
// logged, so a lasting one is logged once; it returns the error now, or "".
// On error the copy is left as it was: the gateway keeps the last good CA.
func SyncClientCA(ctx context.Context, e *sandbox.Env, last string) string {
	g := e.Core.Cluster.Spec.Gateway
	if g == nil || g.ClientCertificates == nil {
		return ""
	}
	changed, err := platform.SyncClientCA(ctx, e.Core.Kube, g.ClientCertificates.TrustBundles)
	if err != nil {
		if msg := err.Error(); msg != last {
			logf(e.Log, "client CA: %s; the gateway keeps the copy it has", msg)
		}
		return err.Error()
	}
	if changed {
		logf(e.Log, "client CA: copied %s to %s/%s", strings.Join(g.ClientCertificates.TrustBundles, ", "), platform.Namespace, platform.ClientCAConfigMap)
	}
	return ""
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

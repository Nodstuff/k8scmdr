package sandbox

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/Nodstuff/k8scmdr/internal/project"
)

// Row is one sandbox in a list.
type Row struct {
	Name, Project, Owner string
	// Ready and Total count the namespace's pods, Jobs' pods excluded.
	Ready, Total int
	// Problem is the first thing wrong, such as "app-0: CrashLoopBackOff".
	Problem    string
	DeployedAt time.Time
	Created    time.Time
	// ExpiresAt is when the reaper deletes the sandbox; zero means never.
	ExpiresAt   time.Time
	Terminating bool
}

// Phase sums a row up in a word.
func (r Row) Phase() string {
	switch {
	case r.Terminating:
		return "Deleting"
	case r.DeployedAt.IsZero():
		return "Deploying"
	case r.Problem != "":
		return "Degraded"
	case r.Ready < r.Total:
		return "Starting"
	default:
		return "Ready"
	}
}

// Names lists the sandboxes on the cluster k reaches.
func Names(ctx context.Context, k kubernetes.Interface) ([]string, error) {
	nss, err := k.CoreV1().Namespaces().List(ctx, metav1.ListOptions{LabelSelector: LabelSandbox})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, ns := range nss.Items {
		if IsSandbox(&ns) {
			out = append(out, ns.Labels[LabelSandbox])
		}
	}
	sort.Strings(out)
	return out, nil
}

// List returns every sandbox on the cluster. It makes three requests
// however many sandboxes there are: their namespaces, every pod, and every
// sandbox record, each across the cluster.
func List(ctx context.Context, e *Env) ([]Row, error) {
	k := e.Core.Kube.CoreV1()
	nss, err := k.Namespaces().List(ctx, metav1.ListOptions{LabelSelector: LabelSandbox})
	if err != nil {
		return nil, err
	}
	var rows []Row
	at := map[string]int{} // namespace → its row
	for i := range nss.Items {
		ns := &nss.Items[i]
		// Namespaces that only carry a sandbox's label are not sandboxes.
		if !IsSandbox(ns) {
			continue
		}
		at[ns.Name] = len(rows)
		rows = append(rows, Row{
			Name: ns.Labels[LabelSandbox], Project: ns.Labels[LabelProject], Owner: ns.Labels[LabelOwner],
			Created: ns.CreationTimestamp.Time, Terminating: ns.Status.Phase == corev1.NamespaceTerminating,
			ExpiresAt: ExpiresAt(ns),
		})
	}
	if len(rows) == 0 {
		return rows, nil
	}
	recs, err := k.Secrets("").List(ctx, metav1.ListOptions{FieldSelector: "metadata.name=" + RecordName})
	if err != nil {
		return nil, err
	}
	for _, sec := range recs.Items {
		if i, ok := at[sec.Namespace]; ok && sec.Name == RecordName {
			if t, err := time.Parse(time.RFC3339, string(sec.Data["deployedAt"])); err == nil {
				rows[i].DeployedAt = t
			}
		}
	}
	pods, err := k.Pods("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	sort.Slice(pods.Items, func(i, j int) bool { return pods.Items[i].Name < pods.Items[j].Name })
	for _, p := range pods.Items {
		i, ok := at[p.Namespace]
		if !ok {
			continue
		}
		ps, r := podState(p), &rows[i]
		if ps.Job {
			continue
		}
		r.Total++
		if ps.Ready {
			r.Ready++
		}
		if ps.Problem != "" && r.Problem == "" {
			r.Problem = ps.Name + ": " + ps.Problem
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
	return rows, nil
}

// Workload is a Deployment, StatefulSet or Job.
type Workload struct {
	Kind, Name   string
	Ready, Want  int32
	Done, Failed bool
}

// Pod is one pod's state.
type Pod struct {
	Name       string
	Phase      string
	Ready      bool
	Restarts   int32
	Problem    string
	Job        bool
	Containers []string
	Started    time.Time
}

// State is everything running in a sandbox.
type State struct {
	Workloads []Workload
	Pods      []Pod
	Events    []string
}

// Status reads a sandbox's workloads, pods and recent warnings.
func Status(ctx context.Context, e *Env, name string) (*State, error) {
	ns := project.Namespace(name)
	k := e.Core.Kube
	st := &State{}
	deps, err := k.AppsV1().Deployments(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	for _, d := range deps.Items {
		st.Workloads = append(st.Workloads, Workload{Kind: "Deployment", Name: d.Name, Ready: d.Status.ReadyReplicas, Want: replicas(d.Spec.Replicas)})
	}
	sts, err := k.AppsV1().StatefulSets(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	for _, s := range sts.Items {
		st.Workloads = append(st.Workloads, Workload{Kind: "StatefulSet", Name: s.Name, Ready: s.Status.ReadyReplicas, Want: replicas(s.Spec.Replicas)})
	}
	jobs, err := k.BatchV1().Jobs(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	for _, j := range jobs.Items {
		st.Workloads = append(st.Workloads, Workload{Kind: "Job", Name: j.Name, Ready: j.Status.Succeeded, Want: completions(j), Done: jobDone(j, batchv1.JobComplete), Failed: jobDone(j, batchv1.JobFailed)})
	}
	pods, err := k.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	for _, p := range pods.Items {
		st.Pods = append(st.Pods, podState(p))
	}
	sort.Slice(st.Pods, func(i, j int) bool { return st.Pods[i].Name < st.Pods[j].Name })
	evs, err := k.CoreV1().Events(ns).List(ctx, metav1.ListOptions{FieldSelector: "type=Warning"})
	if err == nil {
		items := evs.Items
		sort.Slice(items, func(i, j int) bool { return eventTime(items[i]).Before(eventTime(items[j])) })
		if len(items) > 8 {
			items = items[len(items)-8:]
		}
		for _, ev := range items {
			st.Events = append(st.Events, fmt.Sprintf("%s %s/%s: %s", ev.Reason, strings.ToLower(ev.InvolvedObject.Kind), ev.InvolvedObject.Name, strings.TrimSpace(ev.Message)))
		}
	}
	return st, nil
}

func eventTime(ev corev1.Event) time.Time {
	if !ev.LastTimestamp.IsZero() {
		return ev.LastTimestamp.Time
	}
	return ev.EventTime.Time
}

func replicas(r *int32) int32 {
	if r == nil {
		return 1
	}
	return *r
}

func completions(j batchv1.Job) int32 {
	if j.Spec.Completions == nil {
		return 1
	}
	return *j.Spec.Completions
}

func jobDone(j batchv1.Job, t batchv1.JobConditionType) bool {
	return slices.ContainsFunc(j.Status.Conditions, func(c batchv1.JobCondition) bool {
		return c.Type == t && c.Status == corev1.ConditionTrue
	})
}

func podState(p corev1.Pod) Pod {
	out := Pod{Name: p.Name, Phase: string(p.Status.Phase)}
	for _, o := range p.OwnerReferences {
		if o.Kind == "Job" {
			out.Job = true
		}
	}
	if p.Status.StartTime != nil {
		out.Started = p.Status.StartTime.Time
	}
	for _, c := range p.Spec.Containers {
		out.Containers = append(out.Containers, c.Name)
	}
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
			out.Ready = true
		}
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && out.Problem == "" {
			out.Problem = "unschedulable: " + c.Message
		}
	}
	for _, cs := range slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses) {
		out.Restarts += cs.RestartCount
		if w := cs.State.Waiting; w != nil && w.Reason != "" && w.Reason != "ContainerCreating" && w.Reason != "PodInitializing" && out.Problem == "" {
			out.Problem = w.Reason
			if w.Message != "" {
				out.Problem += ": " + firstLine(w.Message)
			}
		}
		if t := cs.State.Terminated; t != nil && t.ExitCode != 0 && out.Problem == "" && !out.Job {
			out.Problem = fmt.Sprintf("%s exited %d", cs.Name, t.ExitCode)
		}
	}
	if out.Job && p.Status.Phase == corev1.PodSucceeded {
		out.Problem = ""
	}
	return out
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	if len(s) > 120 {
		s = s[:120] + "…"
	}
	return s
}

// Logs streams every container of the sandbox's pods (or those whose name
// starts with pod) to w, each line prefixed with pod/container. With
// follow it runs until ctx ends.
func Logs(ctx context.Context, e *Env, name, pod string, follow bool, tail int64, w io.Writer) error {
	ns := project.Namespace(name)
	pods, err := e.Core.Kube.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	n := 0
	for _, p := range pods.Items {
		if pod != "" && !strings.HasPrefix(p.Name, pod) {
			continue
		}
		for _, c := range p.Spec.Containers {
			n++
			wg.Go(func() {
				opts := &corev1.PodLogOptions{Container: c.Name, Follow: follow}
				if tail >= 0 {
					opts.TailLines = &tail
				}
				rc, err := e.Core.Kube.CoreV1().Pods(ns).GetLogs(p.Name, opts).Stream(ctx)
				if err != nil {
					mu.Lock()
					fmt.Fprintf(w, "%s/%s │ (no logs: %v)\n", p.Name, c.Name, err)
					mu.Unlock()
					return
				}
				defer rc.Close()
				sc := bufio.NewScanner(rc)
				sc.Buffer(make([]byte, 64*1024), 1024*1024)
				for sc.Scan() {
					mu.Lock()
					fmt.Fprintf(w, "%s/%s │ %s\n", p.Name, c.Name, sc.Text())
					mu.Unlock()
				}
			})
		}
	}
	if n == 0 {
		return fmt.Errorf("no pods in %s match %q", ns, pod)
	}
	wg.Wait()
	return nil
}

// WaitReady waits until every Deployment and StatefulSet in the sandbox has
// all its replicas ready and no Job has failed, logging what it is still
// waiting for when that changes.
func WaitReady(ctx context.Context, e *Env, name string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	last := ""
	for {
		st, err := Status(ctx, e, name)
		if err != nil {
			return err
		}
		var waiting []string
		for _, w := range st.Workloads {
			switch {
			case w.Kind == "Job" && w.Failed:
				return fmt.Errorf("job %s failed; `k8scmdr logs %s %s` shows why", w.Name, name, w.Name)
			case w.Kind != "Job" && w.Ready < w.Want:
				waiting = append(waiting, fmt.Sprintf("%s %d/%d", w.Name, w.Ready, w.Want))
			}
		}
		if len(waiting) == 0 {
			return nil
		}
		problem := ""
		for _, p := range st.Pods {
			if p.Problem != "" && !p.Job {
				problem = p.Name + ": " + p.Problem
				break
			}
		}
		msg := "  waiting for " + strings.Join(waiting, ", ")
		if problem != "" {
			msg += " (" + problem + ")"
		}
		if msg != last {
			e.logf("%s\n", msg)
			last = msg
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s not ready after %s: %s (see `k8scmdr status %s`)", name, timeout.Round(time.Second), strings.TrimPrefix(msg, "  waiting for "), name)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
}

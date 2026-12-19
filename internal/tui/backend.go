package tui

import (
	"context"
	"io"
	"time"
)

// The TUI has its own small types; cmd/k8scmdr maps k8scmdr's packages onto
// them, so the TUI can be driven by a fake in tests.

// ClusterRow is one cluster.
type ClusterRow struct {
	Name, Provider, Region, Phase, Owner string
	// Gateway is the Gateway API implementation the cluster runs, "" for
	// none yet.
	Gateway string
}

// SandboxRow is one sandbox in the list.
type SandboxRow struct {
	Cluster, Name, Project, Owner string
	// Phase is Ready, Starting, Deploying, Degraded or Deleting.
	Phase        string
	Ready, Total int
	DeployedAt   time.Time
	// ExpiresAt is zero when the sandbox never expires.
	ExpiresAt time.Time
	Problem   string
	// Mine is true when Owner is the caller, by the name the cluster knows
	// them by.
	Mine bool
}

// Key identifies a sandbox across clusters.
func (r SandboxRow) Key() string { return r.Cluster + "/" + r.Name }

// Login is a user and password for a sandbox's apps.
type Login struct{ Email, Password string }

// Workload is a Deployment, StatefulSet or Job.
type Workload struct {
	Kind, Name   string
	Ready, Want  int
	Done, Failed bool
}

// Pod is one pod in a sandbox.
type Pod struct {
	Name, Phase string
	Ready       bool
	Restarts    int
	Problem     string
	Job         bool
}

// Detail is everything known about one sandbox.
type Detail struct {
	URLs      []string
	Login     *Login
	ExpiresAt time.Time
	Project   string
	Addons    []string
	// Source is the checkout its images are built from.
	Source    string
	Workloads []Workload
	Pods      []Pod
	Events    []string
}

// Project is one Project a new sandbox can be made from.
type Project struct {
	Name, Catalogue string
	Addons          []Addon
	// Core lists the core services whose mode can be chosen.
	Core []CoreChoice
	// Builds is true when the Project builds images, so a new sandbox needs
	// a source checkout.
	Builds bool
	// Source suggests a checkout: the one the user's last sandbox of this
	// Project was built from.
	Source string
	// Gateway is the implementation the Project is deployed with; empty
	// means whatever the cluster runs.
	Gateway string
}

// Addon is an optional part of a Project.
type Addon struct {
	Name, Description string
	Requires          []string
}

// CoreChoice is a core service with more than one mode to pick from.
type CoreChoice struct {
	Service string
	Modes   []string
	Default string
}

// NewSandbox is what the new-sandbox form collects.
type NewSandbox struct {
	Project, Name, Cluster, Source string
	// Gateway is installed on a cluster with none yet, when the Project
	// names none.
	Gateway string
	Addons  []string
	Core    map[string]string
	TTL     time.Duration
}

// Deployed is the outcome of creating or redeploying a sandbox.
type Deployed struct {
	URLs      []string
	Login     *Login
	ExpiresAt time.Time
}

// Backend is what the TUI drives. Any field may be nil; the TUI hides what
// it cannot do.
type Backend struct {
	// User is who is running the TUI, shown until a sandbox of theirs names
	// them as the cluster does. Whose a sandbox is comes from
	// SandboxRow.Mine.
	User      string
	Clusters  func(ctx context.Context) ([]ClusterRow, error)
	Sandboxes func(ctx context.Context) ([]SandboxRow, error)
	Detail    func(ctx context.Context, cluster, name string) (Detail, error)
	// Logs streams every pod's logs, each line prefixed "pod/container │ ",
	// until ctx ends.
	Logs func(ctx context.Context, cluster, name string, w io.Writer) error
	// Deploy rebuilds and redeploys, writing progress to w.
	Deploy func(ctx context.Context, cluster, name string, w io.Writer) (Deployed, error)
	// Create makes a new sandbox, writing progress to w.
	Create func(ctx context.Context, n NewSandbox, w io.Writer) (Deployed, error)
	// Down deletes a sandbox, writing progress to w.
	Down func(ctx context.Context, cluster, name string, w io.Writer) error
	// Extend makes a sandbox expire d from now.
	Extend   func(ctx context.Context, cluster, name string, d time.Duration) (time.Time, error)
	Projects func(ctx context.Context) ([]Project, error)
	// ValidateName says why a sandbox name is not allowed.
	ValidateName func(string) error
	OpenURL      func(string) error
	Copy         func(string) error
}

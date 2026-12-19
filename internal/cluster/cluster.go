// Package cluster creates, lists and destroys k8scmdr Clusters. It records
// each cluster in the state Store before touching infrastructure, so a crash
// mid-apply still leaves a record that `cluster ls` shows and `cluster down`
// can clean up.
package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/infra"
	"github.com/Nodstuff/k8scmdr/internal/state"
)

// AnnotationAPIAllowlist holds the comma-separated CIDRs allowed to reach the
// public API endpoint. Each `cluster up` adds the caller's address.
const AnnotationAPIAllowlist = "k8scmdr.dev/api-allowlist"

// AnnotationPublicAPI is "closed" once the public API endpoint is closed
// and the API is reached only through the cluster's VPN.
const AnnotationPublicAPI = "k8scmdr.dev/public-api"

// AnnotationAdminRole is the IAM role ARN with the cluster's admin access
// entry: whoever ran the apply that made the entry. Later applies keep it,
// whoever runs them.
const AnnotationAdminRole = "k8scmdr.dev/admin-role"

// AnnotationAddonVersions holds the EKS add-on versions as comma-separated
// name=version pairs. Applies keep them; a change of spec.eks.version clears
// them, so the add-ons move to the newest versions for the new Kubernetes.
const AnnotationAddonVersions = "k8scmdr.dev/addon-versions"

// Manager runs cluster lifecycles.
type Manager struct {
	Store state.Store
	// NewRunner returns the Terraform runner for one cluster.
	NewRunner func(cluster string, b infra.Backend) infra.Runner
	// Caller returns who runs k8scmdr and in which account. The user is the
	// default owner; the account must match spec.aws.accountId.
	Caller func(ctx context.Context) (Identity, error)
	// PublicIP returns the caller's public IPv4 address.
	PublicIP func(ctx context.Context) (string, error)

	// DefaultTags go on every AWS resource, under spec.aws.tags.
	DefaultTags map[string]string
	// RequiredTags must be present and non-empty after resolution.
	RequiredTags []string
	// Preflight, if set, checks the account would let Terraform create the
	// cluster's instances with these tags, before anything is recorded.
	Preflight func(ctx context.Context, c *v1alpha1.Cluster) error

	// ResizeNodeGroups, if set, moves each existing node group's desired
	// size into its spec's min..max before Terraform runs, which ignores it.
	ResizeNodeGroups func(ctx context.Context, c *v1alpha1.Cluster, log io.Writer) error

	// LookupZone returns the public Route53 zone ID for a DNS name, or ""
	// if there is none yet. Nil skips TLS.
	LookupZone func(ctx context.Context, zone string) (string, error)
	// Platform installs the fixed platform layer after Terraform and empties
	// the cluster before destroy. Nil skips both.
	Platform Platform
	// LoadBalancersGone, if set, waits after the teardown until the load
	// balancers the cluster's Kubernetes made are gone from AWS, so
	// Terraform can delete the VPC.
	LoadBalancersGone func(ctx context.Context, c *v1alpha1.Cluster) error

	StateBucket   string
	StateRegion   string
	AWSProfile    string
	KubeconfigDir string
	// WireGuardDir holds `vpn join` configs; with one, the API is reached
	// through the tunnel when it is up.
	WireGuardDir string
	// Dial checks the API answers through the tunnel; nil dials TCP.
	Dial func(addr string) bool
	Now  func() time.Time
	Log  io.Writer
}

// Platform is the in-cluster layer every cluster runs.
type Platform interface {
	Install(ctx context.Context, c *v1alpha1.Cluster, kubeconfig string) error
	// Teardown deletes what the cluster created in AWS outside Terraform
	// (volumes, load balancers), so destroy leaves nothing behind.
	Teardown(ctx context.Context, c *v1alpha1.Cluster, kubeconfig string) error
}

// OperatorGuard is a Platform that can refuse a spec that turns an operator
// off while objects of its kinds remain. Up asks before Terraform changes
// anything, since turning external-secrets off also removes its IAM role.
type OperatorGuard interface {
	CheckOperators(ctx context.Context, prev, next *v1alpha1.Cluster, kubeconfig string) error
}

// List returns every cluster record.
func (m *Manager) List(ctx context.Context) ([]*v1alpha1.Cluster, error) {
	return m.Store.List(ctx)
}

// Up creates the cluster, or brings an existing one in line with spec.
func (m *Manager) Up(ctx context.Context, spec *v1alpha1.Cluster) (*v1alpha1.Cluster, error) {
	if spec.Spec.Provider != v1alpha1.ClusterProviderEKS {
		return nil, fmt.Errorf("provider %q is not supported yet; only eks", spec.Spec.Provider)
	}
	if spec.Spec.EKS.Network != nil && spec.Spec.EKS.Network.VPCID != "" {
		return nil, errors.New("eks.network.vpcId is not supported yet; use network.create: true")
	}
	if spec.Spec.AWS == nil {
		return nil, errors.New("spec.aws is required for eks")
	}
	id, err := m.Caller(ctx)
	if err != nil {
		return nil, fmt.Errorf("finding your AWS identity: %w", err)
	}
	if id.Account != spec.Spec.AWS.AccountID {
		return nil, fmt.Errorf("your AWS credentials are for account %s but the cluster is in %s; check awsProfile in your k8scmdr config",
			id.Account, spec.Spec.AWS.AccountID)
	}

	c := spec.DeepCopy()
	prev, err := m.Store.Get(ctx, c.Name)
	switch {
	case errors.Is(err, state.ErrNotFound):
		c.CreationTimestamp = metav1.NewTime(m.now())
	case err != nil:
		return nil, err
	default:
		if err := checkImmutable(prev, c); err != nil {
			return nil, err
		}
		c.CreationTimestamp = prev.CreationTimestamp
		c.Annotations = mergeAnnotations(prev.Annotations, c.Annotations)
		c.Status = prev.Status
		if prev.Spec.EKS == nil || prev.Spec.EKS.Version != c.Spec.EKS.Version {
			delete(c.Annotations, AnnotationAddonVersions)
		}
	}

	if c.Spec.Owner == "" {
		c.Spec.Owner = id.User
	}
	c.Spec.AWS.Tags = ResolveTags(m.DefaultTags, c.Spec.AWS.Tags, c.Spec.Owner, c.Name)
	if err := CheckRequiredTags(c.Spec.AWS.Tags, m.RequiredTags); err != nil {
		return nil, err
	}
	if m.Preflight != nil {
		if err := m.Preflight(ctx, c); err != nil {
			return nil, fmt.Errorf("preflight: %w", err)
		}
	}
	ip, err := m.PublicIP(ctx)
	if err != nil {
		return nil, fmt.Errorf("finding your public IP for the API allowlist: %w", err)
	}
	allow := addCIDR(c.Annotations[AnnotationAPIAllowlist], ip+"/32")
	if c.Annotations == nil {
		c.Annotations = map[string]string{}
	}
	c.Annotations[AnnotationAPIAllowlist] = allow
	// A closed public endpoint (by the record, or by this machine's marker,
	// which outlives a failed apply) stays closed while the API answers
	// through this machine's tunnel. Otherwise `cluster up` opens it, as it
	// needs it until it knows the tunnel works: re-running it is how to get
	// back in when the VPN is broken. (Opening it in the same apply as a
	// version change also makes EKS refuse the second update.)
	closed := c.Annotations[AnnotationPublicAPI] == "closed" || m.kubeconfigs().PublicClosed(c.Name)
	keepClosed := closed && m.kubeconfigs().TunnelUp(c.Name)
	if keepClosed {
		c.Annotations[AnnotationPublicAPI] = "closed"
	} else {
		delete(c.Annotations, AnnotationPublicAPI)
	}

	if m.LookupZone != nil {
		id, err := m.LookupZone(ctx, c.Spec.DNS.Zone)
		if err != nil {
			return nil, fmt.Errorf("looking up Route53 zone %s: %w", c.Spec.DNS.Zone, err)
		}
		if id == "" {
			fmt.Fprintf(m.log(), "note: no public Route53 zone for %s yet, so no wildcard certificate; sandboxes get HTTP only\n", c.Spec.DNS.Zone)
		}
		c.Status.HostedZoneID = id
	}

	if g, ok := m.Platform.(OperatorGuard); ok && prev != nil && removesOperator(prev, c) {
		kc, err := m.reach(c.Name)
		if err != nil {
			return nil, fmt.Errorf("checking that no object uses the operators being removed: %w", err)
		}
		if err := g.CheckOperators(ctx, prev, c, kc); err != nil {
			return nil, err
		}
	}

	if err := m.pinAdminRole(ctx, c); err != nil {
		return nil, err
	}
	c.Status.Phase = "Provisioning"
	c.Status.State = m.Store.Location(c.Name)
	c.Status.Registry = registryHost(c)
	setReady(c, metav1.ConditionFalse, "Provisioning", "terraform apply is running", m.now())
	if err := m.Store.Put(ctx, c); err != nil {
		return nil, err
	}

	if m.ResizeNodeGroups != nil && prev != nil {
		if err := m.ResizeNodeGroups(ctx, c, m.log()); err != nil {
			return nil, err
		}
	}
	out, err := m.runner(c.Name).Apply(ctx, Vars(c))
	if err != nil {
		c.Status.Phase = "Degraded"
		setReady(c, metav1.ConditionFalse, "ApplyFailed", err.Error(), m.now())
		_ = m.Store.Put(ctx, c)
		return c, err
	}
	if err := recordApplied(c, out); err != nil {
		return c, err
	}
	if err := m.Store.Put(ctx, c); err != nil {
		return c, err
	}

	eksName := out["cluster_name"]
	if eksName == "" {
		eksName = AWSName(c.Name)
	}
	if _, err := m.writeKubeconfig(c, eksName, out["cluster_endpoint"], out["cluster_ca"]); err != nil {
		return c, err
	}
	c.Status.APIServer = out["cluster_endpoint"]
	c.Status.CertificateAuthority = out["cluster_ca"]
	if err := m.kubeconfigs().SetPublicClosed(c.Name, keepClosed); err != nil {
		return c, err
	}
	kubeconfig, err := m.reach(c.Name)
	if err != nil {
		return c, err
	}
	if err := m.bootstrap(ctx, c, kubeconfig); err != nil {
		return c, err
	}
	if !m.kubeconfigs().TunnelUp(c.Name) {
		fmt.Fprintf(m.log(), "note: the public API endpoint stays open to %s until a machine joins the VPN: `k8scmdr vpn join %s` closes it\n", allow, c.Name)
		return c, nil
	}
	return c, m.ClosePublicAPI(ctx, c.Name)
}

// ClosePublicAPI closes c's public API endpoint, so the API is reached only
// through the cluster's VPN. It refuses unless the API answers through this
// machine's tunnel, which would otherwise be the only way back in.
// `cluster up` opens it again.
func (m *Manager) ClosePublicAPI(ctx context.Context, name string) error {
	if !m.kubeconfigs().TunnelUp(name) {
		return fmt.Errorf("the API does not answer through this machine's tunnel to %s; run `k8scmdr vpn join %s` first", name, name)
	}
	c, err := m.Store.Get(ctx, name)
	if err != nil {
		return err
	}
	if c.Annotations[AnnotationPublicAPI] == "closed" {
		return nil
	}
	if c.Annotations == nil {
		c.Annotations = map[string]string{}
	}
	c.Annotations[AnnotationPublicAPI] = "closed"
	if err := m.pinAdminRole(ctx, c); err != nil {
		return err
	}
	fmt.Fprintf(m.log(), "→ closing %s's public API endpoint; it is reached through the VPN from now on (EKS takes a few minutes)\n", name)
	start := m.now()
	out, err := m.runner(name).Apply(ctx, Vars(c))
	if err != nil {
		return fmt.Errorf("closing the public API endpoint: %w", err)
	}
	if err := recordApplied(c, out); err != nil {
		return err
	}
	if err := m.Store.Put(ctx, c); err != nil {
		return err
	}
	if err := m.kubeconfigs().SetPublicClosed(name, true); err != nil {
		return err
	}
	fmt.Fprintf(m.log(), "✓ public API endpoint closed (%s); `k8scmdr cluster up` opens it again if the VPN breaks\n", m.now().Sub(start).Round(time.Second))
	return nil
}

// Bootstrap (re)installs the platform layer on an existing cluster.
func (m *Manager) Bootstrap(ctx context.Context, name string) (*v1alpha1.Cluster, error) {
	c, err := m.Store.Get(ctx, name)
	if err != nil {
		return nil, err
	}
	kubeconfig, err := m.reach(name)
	if err != nil {
		return nil, err
	}
	return c, m.bootstrap(ctx, c, kubeconfig)
}

func (m *Manager) bootstrap(ctx context.Context, c *v1alpha1.Cluster, kubeconfig string) error {
	if m.Platform != nil {
		c.Status.Phase = "Bootstrapping"
		setReady(c, metav1.ConditionFalse, "Bootstrapping", "installing the platform", m.now())
		if err := m.Store.Put(ctx, c); err != nil {
			return err
		}
		if err := m.Platform.Install(ctx, c, kubeconfig); err != nil {
			c.Status.Phase = "Degraded"
			setReady(c, metav1.ConditionFalse, "BootstrapFailed", err.Error(), m.now())
			_ = m.Store.Put(ctx, c)
			return fmt.Errorf("platform: %w", err)
		}
	}
	c.Status.Phase = "Ready"
	setReady(c, metav1.ConditionTrue, "Ready", "kubeconfig: "+kubeconfig, m.now())
	return m.Store.Put(ctx, c)
}

// ErrHasSandboxes refuses to destroy a cluster that still hosts sandboxes.
var ErrHasSandboxes = errors.New("cluster still hosts sandboxes; pass --force to reap them first")

// Down destroys the cluster and removes its records and kubeconfig.
func (m *Manager) Down(ctx context.Context, name string, force bool) error {
	c, err := m.Store.Get(ctx, name)
	if err != nil {
		if errors.Is(err, state.ErrNotFound) {
			return fmt.Errorf("no cluster named %q in %s", name, m.Store.Location(name))
		}
		return err
	}
	if c.Status.Sandboxes > 0 && !force {
		return ErrHasSandboxes
	}

	c.Status.Phase = "Destroying"
	setReady(c, metav1.ConditionFalse, "Destroying", "terraform destroy is running", m.now())
	if err := m.Store.Put(ctx, c); err != nil {
		return err
	}
	// Without a kubeconfig the apply never got as far as a cluster, so there
	// is nothing in it to empty. A closed public endpoint with the tunnel
	// down is different: the cluster is there, just out of reach.
	kc, reachErr := m.reach(name)
	if reachErr != nil && m.kubeconfigs().PublicClosed(name) && !force {
		c.Status.Phase = "Degraded"
		_ = m.Store.Put(ctx, c)
		return fmt.Errorf("emptying the cluster before destroy: %w", reachErr)
	}
	if m.Platform != nil && reachErr == nil {
		if err := m.Platform.Teardown(ctx, c, kc); err != nil {
			if !force {
				c.Status.Phase = "Degraded"
				setReady(c, metav1.ConditionFalse, "TeardownFailed", err.Error(), m.now())
				_ = m.Store.Put(ctx, c)
				return fmt.Errorf("emptying the cluster before destroy: %w (pass --force to destroy anyway; volumes or load balancers it made may be left in AWS)", err)
			}
			fmt.Fprintf(m.log(), "warning: emptying the cluster failed, destroying anyway: %v\n", err)
		}
	}
	if m.LoadBalancersGone != nil {
		fmt.Fprintln(m.log(), "teardown: waiting for the cluster's load balancers to leave AWS")
		if err := m.LoadBalancersGone(ctx, c); err != nil {
			if !force {
				c.Status.Phase = "Degraded"
				setReady(c, metav1.ConditionFalse, "TeardownFailed", err.Error(), m.now())
				_ = m.Store.Put(ctx, c)
				return fmt.Errorf("%w (pass --force to destroy anyway)", err)
			}
			fmt.Fprintf(m.log(), "warning: %v; destroying anyway\n", err)
		}
	}
	if err := m.runner(name).Destroy(ctx, Vars(c)); err != nil {
		c.Status.Phase = "Degraded"
		setReady(c, metav1.ConditionFalse, "DestroyFailed", err.Error(), m.now())
		_ = m.Store.Put(ctx, c)
		return err
	}
	if err := m.Store.Delete(ctx, name); err != nil {
		return err
	}
	if err := os.Remove(m.KubeconfigPath(name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return m.kubeconfigs().SetPublicClosed(name, false)
}

func (m *Manager) runner(name string) infra.Runner {
	return m.NewRunner(name, infra.Backend{
		Bucket: m.StateBucket,
		Key:    m.Store.TerraformKey(name),
		Region: m.StateRegion,
	})
}

// Vars turns a Cluster into the eks module's inputs.
func Vars(c *v1alpha1.Cluster) map[string]any {
	cidr := "10.60.0.0/16"
	if n := c.Spec.EKS.Network; n != nil && n.CIDR != "" {
		cidr = n.CIDR
	}
	groups := make([]map[string]any, 0, len(c.Spec.EKS.NodeGroups))
	for _, g := range c.Spec.EKS.NodeGroups {
		groups = append(groups, map[string]any{
			"name":           g.Name,
			"instance_types": g.InstanceTypes,
			"min":            g.Min,
			"max":            g.Max,
			"spot":           g.Spot,
			"zones":          max(g.Zones, 1),
			"disk_size":      g.DiskSize,
		})
	}
	var allow []string
	for _, s := range strings.Split(c.Annotations[AnnotationAPIAllowlist], ",") {
		if s = strings.TrimSpace(s); s != "" {
			allow = append(allow, s)
		}
	}
	return map[string]any{
		"name":                         c.Name,
		"account_id":                   c.Spec.AWS.AccountID,
		"region":                       c.Spec.AWS.Region,
		"tags":                         tagsOrEmpty(c.Spec.AWS.Tags),
		"kubernetes_version":           c.Spec.EKS.Version,
		"vpc_cidr":                     cidr,
		"node_groups":                  groups,
		"endpoint_public_access_cidrs": allow,
		"endpoint_public_access":       c.Annotations[AnnotationPublicAPI] != "closed",
		"access_roles":                 accessRoles(c),
		"admin_role":                   c.Annotations[AnnotationAdminRole],
		"addon_versions":               addonVersions(c.Annotations[AnnotationAddonVersions]),
		"registry_host":                registryHost(c),
		"owner":                        c.Spec.Owner,
		"hosted_zone_id":               c.Status.HostedZoneID,
		"external_secrets":             c.Spec.Operators != nil && c.Spec.Operators.ExternalSecrets != nil,
		"pod_identities":               podIdentities(c.Spec.EKS.PodIdentities),
	}
}

// adminEntry is the module's admin access entry in Terraform state.
const adminEntry = `module.eks.aws_eks_access_entry.this["cluster_creator"]`

// pinAdminRole records, for a cluster whose record names no admin role, the
// role its admin access entry already has: a cluster made before the role was
// recorded, or one whose first apply failed after making the entry. Without
// it the next apply would move the entry to whoever runs it. No entry yet
// leaves the record empty, so the next apply makes it for its caller.
func (m *Manager) pinAdminRole(ctx context.Context, c *v1alpha1.Cluster) error {
	if c.Annotations[AnnotationAdminRole] != "" {
		return nil
	}
	r, err := m.runner(c.Name).Attribute(ctx, Vars(c), adminEntry, "principal_arn")
	if err != nil {
		return fmt.Errorf("reading the cluster's admin role from Terraform state: %w; or set metadata.annotations %s in the cluster file", err, AnnotationAdminRole)
	}
	if r != "" {
		c.Annotations[AnnotationAdminRole] = r
	}
	return nil
}

// recordApplied keeps what an apply settled that later applies must not
// change: the admin role and the add-on versions.
func recordApplied(c *v1alpha1.Cluster, out map[string]string) error {
	if c.Annotations == nil {
		c.Annotations = map[string]string{}
	}
	if r := out["admin_role"]; r != "" && c.Annotations[AnnotationAdminRole] == "" {
		c.Annotations[AnnotationAdminRole] = r
	}
	if raw := out["addon_versions"]; raw != "" {
		var vs map[string]string
		if err := json.Unmarshal([]byte(raw), &vs); err != nil {
			return fmt.Errorf("reading terraform output addon_versions %q: %w", raw, err)
		}
		pairs := make([]string, 0, len(vs))
		for name, v := range vs {
			pairs = append(pairs, name+"="+v)
		}
		slices.Sort(pairs)
		c.Annotations[AnnotationAddonVersions] = strings.Join(pairs, ",")
	}
	return nil
}

func addonVersions(s string) map[string]string {
	out := map[string]string{}
	for _, p := range strings.Split(s, ",") {
		if name, v, ok := strings.Cut(strings.TrimSpace(p), "="); ok && name != "" && v != "" {
			out[name] = v
		}
	}
	return out
}

func podIdentities(ps []v1alpha1.PodIdentity) []map[string]any {
	out := make([]map[string]any, 0, len(ps))
	for _, p := range ps {
		out = append(out, map[string]any{
			"name":            p.Name,
			"namespace":       p.Namespace,
			"service_account": p.ServiceAccount,
			"s3_read":         nonNil(p.S3.Read),
			"s3_read_write":   nonNil(p.S3.ReadWrite),
		})
	}
	return out
}

// nonNil keeps Terraform from seeing null for an empty list.
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// removesOperator is whether next turns off an operator prev has on.
func removesOperator(prev, next *v1alpha1.Cluster) bool {
	on := func(c *v1alpha1.Cluster) (cnpg, eso bool) {
		o := c.Spec.Operators
		return o != nil && o.CloudNativePG != nil, o != nil && o.ExternalSecrets != nil
	}
	pc, pe := on(prev)
	nc, ne := on(next)
	return (pc && !nc) || (pe && !ne)
}

// AWSName is what the eks module names a cluster's AWS resources, including
// the EKS cluster itself.
func AWSName(name string) string { return "k8scmdr-" + name }

func tagsOrEmpty(t map[string]string) map[string]string {
	if t == nil {
		return map[string]string{}
	}
	return t
}

func registryHost(c *v1alpha1.Cluster) string {
	return "registry." + c.Name + "." + c.Spec.DNS.Zone
}

func checkImmutable(prev, next *v1alpha1.Cluster) error {
	if prev.Spec.Provider != next.Spec.Provider {
		return fmt.Errorf("provider cannot change after creation (%s → %s)", prev.Spec.Provider, next.Spec.Provider)
	}
	if prev.Spec.AWS != nil && (next.Spec.AWS == nil || prev.Spec.AWS.Region != next.Spec.AWS.Region) {
		return errors.New("aws.region cannot change after creation")
	}
	if prev.Spec.AWS != nil && prev.Spec.AWS.AccountID != next.Spec.AWS.AccountID {
		return errors.New("aws.accountId cannot change after creation")
	}
	return nil
}

func mergeAnnotations(prev, next map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range prev {
		out[k] = v
	}
	for k, v := range next {
		if k == AnnotationAPIAllowlist {
			continue // the allowlist only grows; Up adds to it
		}
		out[k] = v
	}
	return out
}

func addCIDR(list, cidr string) string {
	var items []string
	for _, s := range strings.Split(list, ",") {
		if s = strings.TrimSpace(s); s != "" {
			items = append(items, s)
		}
	}
	if !slices.Contains(items, cidr) {
		items = append(items, cidr)
	}
	return strings.Join(items, ",")
}

func setReady(c *v1alpha1.Cluster, status metav1.ConditionStatus, reason, msg string, now time.Time) {
	meta.SetStatusCondition(&c.Status.Conditions, metav1.Condition{
		Type:               "Ready",
		Status:             status,
		Reason:             reason,
		Message:            msg,
		LastTransitionTime: metav1.NewTime(now),
	})
}

func (m *Manager) log() io.Writer {
	if m.Log == nil {
		return io.Discard
	}
	return m.Log
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

// reach is the kubeconfig that reaches the cluster from here: through the
// VPN when it is up, else the public endpoint.
func (m *Manager) reach(name string) (string, error) {
	return m.kubeconfigs().Path(name)
}

func (m *Manager) kubeconfigs() Kubeconfigs {
	return Kubeconfigs{Dir: m.KubeconfigDir, WireGuardDir: m.WireGuardDir, Dial: m.Dial}
}

// KubeconfigPath is where Up writes the cluster's kubeconfig.
func (m *Manager) KubeconfigPath(name string) string {
	return filepath.Join(m.KubeconfigDir, name+".yaml")
}

// accessRoles is never nil: Terraform cannot iterate over null.
func accessRoles(c *v1alpha1.Cluster) []string {
	if c.Spec.Access == nil || c.Spec.Access.Roles == nil {
		return []string{}
	}
	return c.Spec.Access.Roles
}

// Kubeconfig writes name's kubeconfig from its record if this machine has
// none, such as a colleague's or a CI runner's, and returns its path.
func (m *Manager) Kubeconfig(ctx context.Context, name string) (string, error) {
	path := m.KubeconfigPath(name)
	if _, err := os.Stat(path); err == nil {
		return path, nil
	}
	c, err := m.Store.Get(ctx, name)
	if err != nil {
		return "", fmt.Errorf("cluster %s: %w", name, err)
	}
	if c.Status.APIServer == "" || c.Status.CertificateAuthority == "" {
		return "", fmt.Errorf("cluster %s's record has no API address or CA yet; run `k8scmdr cluster up` for it once more", name)
	}
	// So that, with the tunnel down, k8scmdr says so rather than time out
	// on the closed public endpoint.
	if c.Annotations[AnnotationPublicAPI] == "closed" {
		if err := m.kubeconfigs().SetPublicClosed(name, true); err != nil {
			return "", err
		}
	}
	return m.writeKubeconfig(c, AWSName(name), c.Status.APIServer, c.Status.CertificateAuthority)
}

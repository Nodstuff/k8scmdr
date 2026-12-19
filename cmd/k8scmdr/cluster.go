package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/spf13/cobra"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/kubernetes"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/cluster"
	"github.com/Nodstuff/k8scmdr/internal/config"
	"github.com/Nodstuff/k8scmdr/internal/connect"
	"github.com/Nodstuff/k8scmdr/internal/core"
	"github.com/Nodstuff/k8scmdr/internal/infra"
	"github.com/Nodstuff/k8scmdr/internal/kube"
	"github.com/Nodstuff/k8scmdr/internal/platform"
	reaperimage "github.com/Nodstuff/k8scmdr/internal/reaper/image"
	"github.com/Nodstuff/k8scmdr/internal/sandbox"
	"github.com/Nodstuff/k8scmdr/internal/spec"
	"github.com/Nodstuff/k8scmdr/internal/state"
)

func newCluster() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "cluster",
		Short: "Create, list and destroy clusters that host sandboxes",
		Long: "A cluster is an EKS cluster that k8scmdr creates and destroys with Terraform,\n" +
			"plus the platform it installs on it: certificates, a registry, the reaper,\n" +
			"and optionally a VPN, shared services and operators. Every cluster's record\n" +
			"lives in the state bucket, so any machine with access sees the same list.",
	}
	cmd.AddCommand(newClusterUp(), newClusterBootstrap(), newClusterDown(), newClusterLs(), newClusterKubeconfig(), newClusterEnv(), newClusterConnect(), clusterGatewayCmd())
	return cmd
}

func newClusterUp() *cobra.Command {
	var file string
	var yes bool
	cmd := &cobra.Command{
		Use:   "up -f cluster.yaml",
		Short: "Create a cluster, or apply changes to an existing one",
		Long: "Records the cluster in the state bucket, runs Terraform (a VPC and an EKS\n" +
			"cluster), then installs the platform. It shows what it will do and asks\n" +
			"first. Creating a cluster takes about 15 minutes and costs money until\n" +
			"`cluster down`.\n\n" +
			"Run it again after editing the file to apply the change; it is also how you\n" +
			"upgrade Kubernetes (one minor version at a time) and the platform.",
		Example: "  k8scmdr cluster up -f dev.yaml\n" +
			"  k8scmdr cluster up -f dev.yaml -y   # no prompt, for scripts",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := readCluster(file)
			if err != nil {
				return err
			}
			m, err := newManager(cmd.Context(), cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			if !yes && !confirm(cmd.Context(), cmd.InOrStdin(), cmd.ErrOrStderr(), describeUp(c, m)) {
				return errors.New("cancelled")
			}
			start := time.Now()
			got, err := m.Up(cmd.Context(), c)
			if err != nil {
				return fmt.Errorf("cluster %s: %w\nThe record is kept; fix the cause and rerun `cluster up`, or run `cluster down %s`", c.Name, err, c.Name)
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "\n✓ cluster %s is %s after %s\n", got.Name, got.Status.Phase, time.Since(start).Round(time.Second))
			fmt.Fprintf(out, "  API server: %s\n", got.Status.APIServer)
			kc, err := kubeconfigPath(got.Name)
			if err != nil {
				return fmt.Errorf("cluster %s is up, but: %w", got.Name, err)
			}
			fmt.Fprintf(out, "  export KUBECONFIG=%s\n", shellQuote(kc))
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "Cluster file")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "skip the confirmation prompt")
	_ = cmd.MarkFlagRequired("file")
	return cmd
}

func newClusterBootstrap() *cobra.Command {
	return &cobra.Command{
		Use:   "bootstrap NAME",
		Short: "Install or upgrade the platform layer on an existing cluster, without Terraform",
		Long: "Runs only the last step of `cluster up`: installs or upgrades the platform\n" +
			"(cert-manager, the registry, the reaper, the VPN, the core and operators)\n" +
			"from the cluster's recorded spec. Terraform is not run, so AWS resources\n" +
			"are left as they are. Use it after upgrading k8scmdr, or to repair the\n" +
			"platform.",
		Example: "  k8scmdr cluster bootstrap dev",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			m, err := newManager(cmd.Context(), cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			start := time.Now()
			c, err := m.Bootstrap(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("cluster %s: %w", args[0], err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "\n✓ cluster %s is %s after %s\n", c.Name, c.Status.Phase, time.Since(start).Round(time.Second))
			return nil
		},
	}
}

func newClusterDown() *cobra.Command {
	var yes, force bool
	cmd := &cobra.Command{
		Use:   "down NAME",
		Short: "Destroy a cluster and everything Terraform made for it",
		Long: "Deletes what runs in the cluster in an order that leaves no volumes or load\n" +
			"balancers behind, runs `terraform destroy`, then removes the cluster's\n" +
			"records from the state bucket. It asks first.\n\n" +
			"It refuses while sandboxes remain, and when it cannot reach the cluster to\n" +
			"count them and empty it, such as when the API's public endpoint is closed\n" +
			"and this machine's VPN tunnel is down. --force overrides both; public DNS\n" +
			"records k8scmdr made are removed even then.\n\n" +
			"Ctrl-C stops Terraform gracefully; see docs/clusters.md for recovering\n" +
			"from an interrupted run.",
		Example: "  k8scmdr cluster down dev\n" +
			"  k8scmdr cluster down dev --force -y   # sandboxes and all, no prompt",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			m, err := newManager(cmd.Context(), cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			c, err := m.Store.Get(cmd.Context(), name)
			if err != nil {
				return fmt.Errorf("cluster %s: %w", name, err)
			}
			prompt := fmt.Sprintf("Destroy cluster %s (%s, %s, owner %s)? Everything in it is deleted.",
				name, c.Spec.Provider, region(c), c.Spec.Owner)
			if !yes && !confirm(cmd.Context(), cmd.InOrStdin(), cmd.ErrOrStderr(), prompt) {
				return errors.New("cancelled")
			}
			if err := m.Down(cmd.Context(), name, force); err != nil {
				return fmt.Errorf("cluster %s: %w", name, err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "\n✓ cluster %s destroyed and its records removed\n", name)
			return nil
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "skip the confirmation prompt")
	cmd.Flags().BoolVar(&force, "force", false, "destroy even if sandboxes remain")
	return cmd
}

func newClusterLs() *cobra.Command {
	return &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List every cluster in the state bucket",
		Long: "Lists every cluster recorded in the state bucket, from any machine: its\n" +
			"provider, region, phase (Ready once `cluster up` has finished), owner and age.",
		Example: "  k8scmdr cluster ls",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			m, err := newManager(cmd.Context(), io.Discard)
			if err != nil {
				return err
			}
			list, err := m.List(cmd.Context())
			if unreadable(err) {
				fmt.Fprintln(cmd.ErrOrStderr(), "warning:", err)
			} else if err != nil {
				return err
			}
			if len(list) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No clusters.")
				return nil
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "NAME\tPROVIDER\tREGION\tPHASE\tOWNER\tAGE")
			for _, c := range list {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", c.Name, c.Spec.Provider, region(c),
					c.Status.Phase, c.Spec.Owner, age(c.CreationTimestamp.Time))
			}
			return w.Flush()
		},
	}
}

func newClusterEnv() *cobra.Command {
	return &cobra.Command{
		Use:   "env NAME",
		Short: "Print the shell exports that point kubectl and the AWS CLI at a cluster",
		Long: "Prints KUBECONFIG (through the VPN tunnel when it is up), AWS_PROFILE and\n" +
			"AWS_REGION for the cluster, with its EKS name and hostnames as comments.\n" +
			"Use it to run kubectl, helm or the AWS CLI against the cluster by hand.",
		Example: "  eval \"$(k8scmdr cluster env dev)\"\n" +
			"  kubectl get pods -A",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			m, err := newManager(cmd.Context(), cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			c, err := m.Store.Get(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("cluster %s: %w", args[0], err)
			}
			if _, err := m.Kubeconfig(cmd.Context(), args[0]); err != nil {
				return err
			}
			kc, err := kubeconfigPath(args[0])
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "export KUBECONFIG=%s\n", shellQuote(kc))
			if cfg.AWSProfile != "" {
				fmt.Fprintf(w, "export AWS_PROFILE=%s\n", shellQuote(cfg.AWSProfile))
			}
			if c.Spec.AWS != nil {
				fmt.Fprintf(w, "export AWS_REGION=%s\n", shellQuote(c.Spec.AWS.Region))
			}
			fmt.Fprintf(w, "# EKS cluster and kubectl context: %s\n", cluster.AWSName(c.Name))
			domain := c.Name + "." + c.Spec.DNS.Zone
			fmt.Fprintf(w, "# sandboxes: https://<name>.%s  registry: registry.%s\n", domain, domain)
			return nil
		},
	}
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func newClusterKubeconfig() *cobra.Command {
	var as string
	cmd := &cobra.Command{
		Use:   "kubeconfig NAME",
		Short: "Print the path of a cluster's kubeconfig, writing it first on a machine that has none",
		Long: `Print the path of a cluster's kubeconfig, writing it first on a machine
that has none. The kubeconfig holds no credential: it gets a token from
` + "`aws eks get-token`" + ` with your AWS profile each time. When this machine's
VPN tunnel is up, the path printed is the one that goes through it, so run
it again after joining or leaving the VPN.

With --as, write and print a kubeconfig that acts as one of the cluster's
spec.access.namespaced identities instead: it may change only that
identity's namespaces, so the platform's releases and other tenants are out
of its reach.`,
		Example: `  export KUBECONFIG=$(k8scmdr cluster kubeconfig dev)
  export KUBECONFIG=$(k8scmdr cluster kubeconfig dev --as hub)`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			m, err := newManager(cmd.Context(), cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			if as != "" {
				p, err := m.NamespacedKubeconfig(cmd.Context(), args[0], as)
				if err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), p)
				return nil
			}
			if _, err := m.Kubeconfig(cmd.Context(), args[0]); err != nil {
				return err
			}
			p, err := kubeconfigPath(args[0])
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), p)
			return nil
		},
	}
	cmd.Flags().StringVar(&as, "as", "", "act as this spec.access.namespaced identity")
	return cmd
}

func kubeconfigPath(name string) (string, error) {
	dir, err := config.Dir()
	if err != nil {
		return "", err
	}
	return kubeconfigs(dir).Path(name)
}

func kubeconfigs(configDir string) cluster.Kubeconfigs {
	return cluster.Kubeconfigs{Dir: filepath.Join(configDir, "kubeconfig"), WireGuardDir: filepath.Join(configDir, "wireguard")}
}

// tunnelAPI checks name's API answers through this machine's VPN tunnel;
// it needs no gateway or sandbox, so it works on a cluster just made.
func tunnelAPI(name string) (string, error) {
	dir, err := config.Dir()
	if err != nil {
		return "", err
	}
	addr, ok := kubeconfigs(dir).TunnelAPI(name)
	switch {
	case addr == "":
		return "", fmt.Errorf("no tunnel config for %s; run `k8scmdr vpn join %s`", name, name)
	case !ok:
		return addr, fmt.Errorf("%s does not answer", addr)
	}
	return addr, nil
}

func newClusterConnect() *cobra.Command {
	var httpPort, registryPort int
	var verbose bool
	cmd := &cobra.Command{
		Use:   "connect NAME",
		Short: "Reach a cluster's sandboxes and registry from this machine",
		Long: "Serves every sandbox at http://<name>.<cluster>.localhost:PORT and the\n" +
			"cluster's registry at localhost:PORT, through port-forwards. Nothing is\n" +
			"exposed outside the cluster. Runs until Ctrl-C.",
		Example: "  k8scmdr cluster connect dev\n" +
			"  curl http://alice-myapp.dev.localhost:8080",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			kc, err := kubeconfigPath(args[0])
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			log := io.Discard
			if verbose {
				log = cmd.ErrOrStderr()
			}
			// client-go reports broken forwards as unhandled errors;
			// connect recovers from them, so they are noise unless -v.
			utilruntime.ErrorHandlers = []utilruntime.ErrorHandler{
				func(_ context.Context, err error, msg string, kv ...any) {
					fmt.Fprintln(log, "connect:", utilruntime.ErrorToString(err, msg, kv...))
				},
			}
			s, err := connect.Start(ctx, connect.Options{
				Kubeconfig:   kc,
				HTTPAddr:     fmt.Sprintf("127.0.0.1:%d", httpPort),
				RegistryAddr: fmt.Sprintf("127.0.0.1:%d", registryPort),
				// A default port that is taken (8080 often is) gives way to
				// a free one; a port given with a flag does not.
				AnyPortIfBusy: !cmd.Flags().Changed("http-port") && !cmd.Flags().Changed("registry-port"),
				Log:           log,
			})
			if err != nil {
				return fmt.Errorf("cluster %s: %w", args[0], err)
			}
			g := s.Gateway
			_, hp, _ := net.SplitHostPort(s.HTTP.String())
			_, rp, _ := net.SplitHostPort(s.Registry.String())
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Connected to %s. Ctrl-C to stop.\n\n", args[0])
			fmt.Fprintf(out, "  Sandboxes  http://%s:%s  →  <name>.%s\n", g.LocalHost("<name>"), hp, g.Domain)
			fmt.Fprintf(out, "  Registry   push localhost:%s/<repo>:<tag>\n", rp)
			fmt.Fprintf(out, "             pods pull registry.%s/<repo>:<tag>\n", g.Domain)
			return s.Wait(ctx)
		},
	}
	cmd.Flags().IntVar(&httpPort, "http-port", 8080, "local port for sandboxes; a free one when the default is taken")
	cmd.Flags().IntVar(&registryPort, "registry-port", 5055, "local port for the registry (5000 is taken by AirPlay on macOS)")
	cmd.Flags().BoolVarP(&verbose, "verbose", "v", false, "log port-forward activity")
	return cmd
}

func readCluster(file string) (*v1alpha1.Cluster, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	docs, err := spec.Parse(f)
	if err != nil {
		return nil, err
	}
	if len(docs) != 1 || docs[0].Kind != "Cluster" {
		return nil, fmt.Errorf("%s: want exactly one Cluster document", file)
	}
	return docs[0].Object.(*v1alpha1.Cluster), nil
}

func newManager(ctx context.Context, log io.Writer) (*cluster.Manager, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	if err := cfg.RequireState(); err != nil {
		return nil, err
	}
	opts := []func(*awsconfig.LoadOptions) error{awsconfig.WithRegion(cfg.State.Region)}
	if cfg.AWSProfile != "" {
		opts = append(opts, awsconfig.WithSharedConfigProfile(cfg.AWSProfile))
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("loading AWS config: %w", err)
	}
	cfgDir, err := config.Dir()
	if err != nil {
		return nil, err
	}
	cacheDir, err := config.CacheDir()
	if err != nil {
		return nil, err
	}
	// One provider download (the AWS provider is ~600 MB unpacked) shared by
	// every cluster's working directory, unless the user already has a cache.
	tfEnv := map[string]string{}
	if os.Getenv("TF_PLUGIN_CACHE_DIR") == "" {
		plugins := filepath.Join(cacheDir, "terraform-plugins")
		if err := os.MkdirAll(plugins, 0o755); err != nil {
			return nil, err
		}
		tfEnv["TF_PLUGIN_CACHE_DIR"] = plugins
	}
	if cfg.AWSProfile != "" {
		tfEnv["AWS_PROFILE"] = cfg.AWSProfile
	}
	return &cluster.Manager{
		Store: &state.S3{Client: s3.NewFromConfig(awsCfg), Bucket: cfg.State.Bucket},
		NewRunner: func(name string, b infra.Backend) infra.Runner {
			return &infra.TerraformRunner{
				Module:  infra.ModuleEKS,
				WorkDir: filepath.Join(cacheDir, "clusters", name, "tf"),
				Backend: b,
				Env:     tfEnv,
				Log:     log,
			}
		},
		Caller:            cluster.CallerFromSTS(sts.NewFromConfig(awsCfg)),
		DefaultTags:       cfg.Tags,
		RequiredTags:      cfg.RequiredTags,
		Preflight:         cluster.PreflightEC2(awsCfg),
		LookupZone:        cluster.ZoneFromRoute53(route53.NewFromConfig(awsCfg)),
		ResizeNodeGroups:  cluster.NodeGroupsFromEKS(awsCfg),
		LoadBalancersGone: cluster.LoadBalancersFromAWS(awsCfg),
		Platform:          platformFor(cfg, cacheDir, log, route53.NewFromConfig(awsCfg)),
		ListSandboxes:     listSandboxes,
		Version:           buildVersion(),
		PublicIP:          cluster.PublicIPFromAWS,
		StateBucket:       cfg.State.Bucket,
		StateRegion:       cfg.State.Region,
		AWSProfile:        cfg.AWSProfile,
		KubeconfigDir:     filepath.Join(cfgDir, "kubeconfig"),
		WireGuardDir:      filepath.Join(cfgDir, "wireguard"),
		Log:               log,
	}, nil
}

// unreadable is whether err only says some cluster records could not be
// read, so the readable ones that came with it can still be shown.
func unreadable(err error) bool {
	var u *state.UnreadableError
	return errors.As(err, &u)
}

// listSandboxes names the sandboxes on the cluster behind kubeconfig.
func listSandboxes(ctx context.Context, kubeconfig string) ([]string, error) {
	rc, err := kube.RESTConfig(kubeconfig)
	if err != nil {
		return nil, err
	}
	rc.Timeout = 30 * time.Second
	k, err := kubernetes.NewForConfig(rc)
	if err != nil {
		return nil, err
	}
	return sandbox.Names(ctx, k)
}

func platformFor(cfg *config.Config, cacheDir string, log io.Writer, dns *route53.Client) withReaper {
	return withReaper{core.Platform{ForClusters: forClusters(cfg, cacheDir, log, platform.Route53Records{Client: dns})}}
}

// forClusters is the platform installer for `cluster up` and for a
// sandbox's gateway alike. records may be nil where the cluster's record is
// not saved afterwards: public DNS is then left to `cluster up`.
func forClusters(cfg *config.Config, cacheDir string, log io.Writer, records platform.Records) platform.ForClusters {
	return platform.ForClusters{CacheDir: cacheDir, Log: log, ACMEEmail: cfg.ACME.Email, ACMEStaging: cfg.ACME.Staging, Records: records}
}

// withReaper installs the platform and core, then the reaper, which
// deletes sandboxes when their ttl passes. It is installed from here, not
// from core, because the reaper's own binary imports core.
type withReaper struct{ core.Platform }

func (p withReaper) Install(ctx context.Context, c *v1alpha1.Cluster, kubeconfig string) error {
	if err := p.Platform.Install(ctx, c, kubeconfig); err != nil {
		return err
	}
	rc, err := kube.RESTConfig(kubeconfig)
	if err != nil {
		return err
	}
	k, err := kubernetes.NewForConfig(rc)
	if err != nil {
		return err
	}
	return reaperimage.Install(ctx, p.Installer(kubeconfig), rc, k, c, p.Log)
}

func describeUp(c *v1alpha1.Cluster, m *cluster.Manager) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Create or update EKS cluster %s in %s (Kubernetes %s):\n", c.Name, region(c), c.Spec.EKS.Version)
	for _, g := range c.Spec.EKS.NodeGroups {
		capacity := "on-demand"
		if g.Spot {
			capacity = "spot"
		}
		fmt.Fprintf(&b, "  node group %s: %s, %d–%d nodes, %s\n", g.Name, strings.Join(g.InstanceTypes, ","), g.Min, g.Max, capacity)
	}
	fmt.Fprintf(&b, "  plus a VPC with one NAT gateway, all named k8scmdr-%s, in account %s\n", c.Name, c.Spec.AWS.AccountID)
	fmt.Fprintf(&b, "  state in %s\n", m.Store.Location(c.Name))
	b.WriteString("This takes about 15 minutes and costs money until `cluster down`. Continue?")
	return b.String()
}

// confirm is whether the answer to prompt is yes. A cancelled ctx (Ctrl-C)
// is a no: the read on in does not return on a signal, so it is left behind.
func confirm(ctx context.Context, in io.Reader, out io.Writer, prompt string) bool {
	fmt.Fprintf(out, "%s [y/N] ", prompt)
	answer := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(in).ReadString('\n')
		answer <- line
	}()
	select {
	case <-ctx.Done():
		fmt.Fprintln(out)
		return false
	case line := <-answer:
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "y", "yes":
			return true
		}
		return false
	}
}

func region(c *v1alpha1.Cluster) string {
	if c.Spec.AWS == nil {
		return "-"
	}
	return aws.ToString(&c.Spec.AWS.Region)
}

func age(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := time.Since(t)
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

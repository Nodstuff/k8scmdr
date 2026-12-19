// Package infra runs k8scmdr's embedded Terraform modules. Each module ships
// inside the binary; a run extracts it into a per-cluster working directory,
// writes its inputs as a tfvars file, and drives the terraform (or tofu)
// binary on PATH through terraform-exec.
package infra

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/terraform-exec/tfexec"
	tfjson "github.com/hashicorp/terraform-json"
)

//go:embed tf/eks/*.tf tf/eks/.terraform.lock.hcl
var modules embed.FS

// Module names an embedded Terraform root module.
type Module string

// ModuleEKS creates a VPC and an arm64 EKS cluster.
const ModuleEKS Module = "eks"

// Backend is where a run keeps its Terraform state.
type Backend struct {
	Bucket string
	Key    string
	Region string
}

// Runner applies and destroys one module instance. It is an interface so the
// cluster orchestration can be tested without Terraform or AWS.
type Runner interface {
	Apply(ctx context.Context, vars map[string]any) (map[string]string, error)
	Destroy(ctx context.Context, vars map[string]any) error
	// Attribute returns a string attribute of the resource at address in
	// the module's state, or "" when state holds no such resource.
	Attribute(ctx context.Context, vars map[string]any, address, attribute string) (string, error)
}

// TerraformRunner runs a module with the terraform or tofu binary.
type TerraformRunner struct {
	Module  Module
	WorkDir string
	Backend Backend
	// Env is passed to terraform, such as AWS_PROFILE.
	Env map[string]string
	// Log receives terraform's output as it runs.
	Log io.Writer
}

// Apply initialises the backend, applies the module and returns its outputs.
func (r *TerraformRunner) Apply(ctx context.Context, vars map[string]any) (map[string]string, error) {
	ctx = interruptible(ctx)
	tf, err := r.prepare(ctx, vars)
	if err != nil {
		return nil, err
	}
	if err := tf.Apply(ctx); err != nil {
		return nil, fmt.Errorf("terraform apply: %w", err)
	}
	raw, err := tf.Output(ctx)
	if err != nil {
		return nil, fmt.Errorf("terraform output: %w", err)
	}
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		var s string
		if err := json.Unmarshal(v.Value, &s); err != nil {
			out[k] = string(v.Value) // not a string output; keep the JSON
			continue
		}
		out[k] = s
	}
	return out, nil
}

// Destroy initialises the backend and destroys everything the module made.
func (r *TerraformRunner) Destroy(ctx context.Context, vars map[string]any) error {
	ctx = interruptible(ctx)
	tf, err := r.prepare(ctx, vars)
	if err != nil {
		return err
	}
	if err := tf.Destroy(ctx); err != nil {
		return fmt.Errorf("terraform destroy: %w", err)
	}
	return nil
}

// Attribute reads the module's state; nothing it holds reaches Log.
func (r *TerraformRunner) Attribute(ctx context.Context, vars map[string]any, address, attribute string) (string, error) {
	tf, err := r.prepare(ctx, vars)
	if err != nil {
		return "", err
	}
	// State holds secrets, such as the VPN's keys.
	tf.SetStdout(io.Discard)
	st, err := tf.Show(ctx)
	if err != nil {
		return "", fmt.Errorf("terraform show: %w", err)
	}
	if st.Values == nil {
		return "", nil
	}
	return findAttribute(st.Values.RootModule, address, attribute)
}

func findAttribute(mod *tfjson.StateModule, address, attribute string) (string, error) {
	if mod == nil {
		return "", nil
	}
	for _, res := range mod.Resources {
		if res.Address != address {
			continue
		}
		v, ok := res.AttributeValues[attribute].(string)
		if !ok {
			return "", fmt.Errorf("%s in Terraform state has no string %s", address, attribute)
		}
		return v, nil
	}
	for _, child := range mod.ChildModules {
		if v, err := findAttribute(child, address, attribute); v != "" || err != nil {
			return v, err
		}
	}
	return "", nil
}

func (r *TerraformRunner) prepare(ctx context.Context, vars map[string]any) (*tfexec.Terraform, error) {
	if err := Extract(r.Module, r.WorkDir); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(vars, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(r.WorkDir, "k8scmdr.auto.tfvars.json"), data, 0o600); err != nil {
		return nil, err
	}

	bin, err := findTerraform()
	if err != nil {
		return nil, err
	}
	tf, err := tfexec.NewTerraform(r.WorkDir, bin)
	if err != nil {
		return nil, err
	}
	if err := tf.SetEnv(buildEnv(os.Environ(), r.Env)); err != nil {
		return nil, err
	}
	if runtime.GOOS != "windows" {
		if err := tf.SetWaitDelay(interruptGrace); err != nil {
			return nil, err
		}
	}
	if r.Log != nil {
		tf.SetStdout(r.Log)
		tf.SetStderr(r.Log)
	}

	err = tf.Init(ctx,
		tfexec.Reconfigure(true),
		tfexec.BackendConfig("bucket="+r.Backend.Bucket),
		tfexec.BackendConfig("key="+r.Backend.Key),
		tfexec.BackendConfig("region="+r.Backend.Region),
		tfexec.BackendConfig("use_lockfile=true"),
	)
	if err != nil {
		return nil, fmt.Errorf("terraform init: %w", err)
	}
	return tf, nil
}

// Extract writes an embedded module's files into dir, replacing any older
// copy, and removes Terraform files the module no longer has, which
// Terraform would otherwise still load. The .terraform cache in dir is kept,
// so providers download once.
func Extract(m Module, dir string) error {
	root := path.Join("tf", string(m))
	entries, err := fs.ReadDir(modules, root)
	if err != nil {
		return fmt.Errorf("unknown module %q: %w", m, err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	embedded := map[string]bool{}
	for _, e := range entries {
		embedded[e.Name()] = true
	}
	old, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range old {
		name := e.Name()
		if e.Type().IsRegular() && !embedded[name] && (strings.HasSuffix(name, ".tf") || strings.HasSuffix(name, ".tf.json")) {
			if err := os.Remove(filepath.Join(dir, name)); err != nil {
				return fmt.Errorf("removing %s, which this k8scmdr's module no longer has: %w", name, err)
			}
		}
	}
	for _, e := range entries {
		data, err := modules.ReadFile(path.Join(root, e.Name()))
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, e.Name()), data, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// interruptGrace is how long an interrupted Terraform gets to finish the
// operations in flight (creating or deleting an EKS cluster takes over ten
// minutes), record them in its state and release its lock, before it is
// killed.
const interruptGrace = 20 * time.Minute

// interruptible is the context Terraform runs under. Cancelling it makes
// terraform-exec interrupt Terraform. On Linux terraform-exec puts
// Terraform in its own process group, so that is how a Ctrl-C reaches it.
// Elsewhere Terraform shares the terminal's process group and gets the
// Ctrl-C itself; cancelling as well would interrupt it twice, which makes it
// exit at once, leaving its state lock behind.
func interruptible(ctx context.Context) context.Context {
	if runtime.GOOS == "linux" {
		return ctx
	}
	return context.WithoutCancel(ctx)
}

func findTerraform() (string, error) {
	for _, name := range []string{"terraform", "tofu"} {
		if p, err := exec.LookPath(name); err == nil {
			return p, nil
		}
	}
	return "", errors.New("neither terraform nor tofu is on PATH; install one (Terraform ≥ 1.10)")
}

// buildEnv is the caller's environment plus extra. tfexec's SetEnv replaces
// the whole environment, so without the base terraform would lose HOME (and
// with it the AWS SSO cache) and PATH. tfexec sets TF_IN_AUTOMATION itself
// and refuses variables it manages, so those are dropped.
// tfexecManaged mirrors terraform-exec's prohibitedEnvVars.
var tfexecManaged = []string{
	"TF_IN_AUTOMATION", "TF_INPUT", "TF_LOG", "TF_LOG_CORE", "TF_LOG_PATH", "TF_LOG_PROVIDER",
	"TF_REATTACH_PROVIDERS", "TF_APPEND_USER_AGENT", "TF_WORKSPACE", "TF_DISABLE_PLUGIN_TLS", "TF_SKIP_PROVIDER_VERIFY",
}

func buildEnv(base []string, extra map[string]string) map[string]string {
	env := make(map[string]string, len(base)+len(extra))
	for _, kv := range base {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	for k, v := range extra {
		env[k] = v
	}
	for k := range env {
		if slices.Contains(tfexecManaged, k) || strings.HasPrefix(k, "TF_VAR_") || strings.HasPrefix(k, "TF_CLI_ARGS") {
			delete(env, k)
		}
	}
	return env
}

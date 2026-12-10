package infra

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestExtractWritesModuleAndLockFile(t *testing.T) {
	dir := t.TempDir()
	if err := Extract(ModuleEKS, dir); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"main.tf", "variables.tf", "outputs.tf", "versions.tf", ".terraform.lock.hcl"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("missing %s: %v", f, err)
		}
	}
}

// TestModuleValidates runs `terraform init -backend=false && terraform
// validate` on the embedded module. It downloads providers and registry
// modules, so it only runs when K8SCMDR_TF_VALIDATE=1.
func TestModuleValidates(t *testing.T) {
	if os.Getenv("K8SCMDR_TF_VALIDATE") != "1" {
		t.Skip("set K8SCMDR_TF_VALIDATE=1 to run terraform validate")
	}
	bin, err := findTerraform()
	if err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	if err := Extract(ModuleEKS, dir); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-backend=false", "-input=false"}, {"validate"}} {
		cmd := exec.Command(bin, args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("terraform %v: %v\n%s", args, err, out)
		}
	}
}

func TestBuildEnvKeepsCallerEnvAndDropsManaged(t *testing.T) {
	env := buildEnv([]string{"HOME=/h", "PATH=/bin", "TF_IN_AUTOMATION=1", "TF_VAR_x=1", "TF_CLI_ARGS_plan=-x", "A=b=c"},
		map[string]string{"AWS_PROFILE": "p", "TF_LOG": "debug"})
	want := map[string]string{"HOME": "/h", "PATH": "/bin", "A": "b=c", "AWS_PROFILE": "p"}
	if !maps.Equal(env, want) {
		t.Fatalf("env = %v, want %v", env, want)
	}
}

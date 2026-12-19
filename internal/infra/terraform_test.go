package infra

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	tfjson "github.com/hashicorp/terraform-json"
)

// The admin entry sits in a child module; a miss reads as "" (no entry yet),
// so a lookup that stops at the root would silently move the cluster's admin.
func TestFindAttribute(t *testing.T) {
	const addr = `module.eks.aws_eks_access_entry.this["cluster_creator"]`
	root := &tfjson.StateModule{
		Resources: []*tfjson.StateResource{{Address: "aws_vpc_endpoint.s3"}},
		ChildModules: []*tfjson.StateModule{
			{Address: "module.vpc"},
			{Address: "module.eks", Resources: []*tfjson.StateResource{
				{Address: `module.eks.aws_eks_access_entry.this["ci"]`, AttributeValues: map[string]any{"principal_arn": "arn:ci"}},
				{Address: addr, AttributeValues: map[string]any{"principal_arn": "arn:admin"}},
				{Address: "module.eks.aws_eks_cluster.this[0]", AttributeValues: map[string]any{"version": nil}},
			}},
		},
	}
	for _, tc := range []struct {
		addr, attr, want string
		wantErr          bool
	}{
		{addr: addr, attr: "principal_arn", want: "arn:admin"},
		{addr: `module.eks.aws_eks_access_entry.this["other"]`, attr: "principal_arn"},
		{addr: "module.eks.aws_eks_cluster.this[0]", attr: "version", wantErr: true},
	} {
		got, err := findAttribute(root, tc.addr, tc.attr)
		if got != tc.want || (err != nil) != tc.wantErr {
			t.Errorf("findAttribute(%s, %s) = %q, %v; want %q, error %v", tc.addr, tc.attr, got, err, tc.want, tc.wantErr)
		}
	}
}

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

func TestExtractRemovesStaleModuleFiles(t *testing.T) {
	dir := t.TempDir()
	keep := []string{".terraform/providers/p", "terraform.tfstate", "k8scmdr.auto.tfvars.json", "notes.txt"}
	for _, f := range append([]string{"old.tf", "old.tf.json"}, keep...) {
		p := filepath.Join(dir, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := Extract(ModuleEKS, dir); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"old.tf", "old.tf.json"} {
		if _, err := os.Stat(filepath.Join(dir, f)); !os.IsNotExist(err) {
			t.Errorf("%s: want removed, stat err = %v", f, err)
		}
	}
	for _, f := range append(keep, "main.tf") {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("%s: want kept: %v", f, err)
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

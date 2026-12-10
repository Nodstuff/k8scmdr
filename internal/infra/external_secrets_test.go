package infra

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// external-secrets may read this cluster's names and nothing else; the
// module is only validated, never planned, in tests, so pin the scope here.
func TestExternalSecretsRoleIsScopedToTheCluster(t *testing.T) {
	dir := t.TempDir()
	if err := Extract(ModuleEKS, dir); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "main.tf"))
	if err != nil {
		t.Fatal(err)
	}
	_, block, ok := strings.Cut(string(b), `module "external_secrets_pod_identity"`)
	if !ok {
		t.Fatal("no external_secrets_pod_identity module")
	}
	for _, want := range []string{
		"count   = var.external_secrets ? 1 : 0",
		// policy_statements are only attached with this.
		"attach_custom_policy = true",
		`"secretsmanager:GetSecretValue", "secretsmanager:DescribeSecret", "secretsmanager:ListSecretVersionIds"`,
		`"arn:aws:secretsmanager:${var.region}:${var.account_id}:secret:k8scmdr/${var.name}/*"`,
		`"ssm:GetParameter", "ssm:GetParameters"`,
		`"arn:aws:ssm:${var.region}:${var.account_id}:parameter/k8scmdr/${var.name}/*"`,
		`namespace       = "external-secrets"`,
		`service_account = "external-secrets"`,
	} {
		if !strings.Contains(block, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(block, `"*"`) || strings.Contains(block, "attach_external_secrets_policy") {
		t.Error("the role must carry only the two scoped statements")
	}
}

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

// Only the platform's Issuer, through its service account, may write the
// wildcard's challenge record, and nothing else in a zone other clusters
// may share. The platform builds the role's ARN from its name.
func TestACMERoleIsScopedToTheCluster(t *testing.T) {
	dir := t.TempDir()
	if err := Extract(ModuleEKS, dir); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "main.tf"))
	if err != nil {
		t.Fatal(err)
	}
	tf := string(b)
	for _, want := range []string{
		`name               = "${local.aws_name}-acme"`,
		`values   = ["system:serviceaccount:k8scmdr-system:k8scmdr-acme"]`,
		`variable = "${module.eks.oidc_provider}:aud"`,
		`variable = "route53:ChangeResourceRecordSetsNormalizedRecordNames"`,
		`values   = ["_acme-challenge.${lower(trimsuffix(var.domain, "."))}"]`,
		`values   = ["TXT"]`,
	} {
		if !strings.Contains(tf, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(tf, "attach_cert_manager_policy") || strings.Contains(tf, `namespace       = "cert-manager"`) {
		t.Error("cert-manager itself must get no AWS role: any namespace's Issuer could use it")
	}
}

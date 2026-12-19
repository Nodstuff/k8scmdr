locals {
  # Every AWS name is prefixed, so a cluster can never collide with resources
  # someone else made in the same account (IAM roles, log groups, the VPC).
  aws_name = "k8scmdr-${var.name}"

  # AWS's cap on an IAM role's name prefix. A longer one becomes an exact name;
  # shorter ones stay prefixes, because changing a role's name replaces it.
  max_name_prefix = 38

  # var.tags comes from k8scmdr (config defaults + spec.aws.tags, resolved);
  # the k8scmdr.dev/* keys always win.
  tags = merge(var.tags, {
    "k8scmdr.dev/cluster" = var.name
    "k8scmdr.dev/owner"   = var.owner
    "k8scmdr.dev/managed" = "true"
  })

  # The cluster's admin: the role recorded for it, or on its first apply
  # the role running that apply. k8scmdr records it from the admin_role
  # output.
  admin_role = var.admin_role != "" ? var.admin_role : data.aws_iam_session_context.current.issuer_arn
  admin_entry = {
    principal_arn = local.admin_role
    policy_associations = {
      admin = {
        policy_arn   = "arn:aws:eks::aws:cluster-access-policy/AmazonEKSClusterAdminPolicy"
        access_scope = { type = "cluster" }
      }
    }
  }

  azs = slice(data.aws_availability_zones.available.names, 0, 2)

  # Node bootstrap, merged by nodeadm into its defaults:
  #  - containerd reads per-registry hosts.toml files from /etc/containerd/certs.d;
  #  - registry_host is redirected to the in-cluster registry on the node itself,
  #    so pods use the same image name the laptop pushed to (see M2).
  nodeadm_config = <<-YAML
    apiVersion: node.eks.aws/v1alpha1
    kind: NodeConfig
    spec:
      containerd:
        config: |
          [plugins."io.containerd.cri.v1.images".registry]
          config_path = "/etc/containerd/certs.d"
  YAML

  hosts_toml_script = <<-SH
    #!/bin/bash
    set -euo pipefail
    mkdir -p /etc/containerd/certs.d/${var.registry_host}
    cat > /etc/containerd/certs.d/${var.registry_host}/hosts.toml <<'TOML'
    server = "https://${var.registry_host}"

    [host."${var.registry_mirror}"]
      capabilities = ["pull", "resolve"]
    TOML
  SH
}

data "aws_caller_identity" "current" {}

# The IAM role behind the caller's session (an assumed-role ARN names a
# session, which an access entry cannot use).
data "aws_iam_session_context" "current" {
  arn = data.aws_caller_identity.current.arn
}

data "aws_availability_zones" "available" {
  state = "available"
}

module "vpc" {
  source  = "terraform-aws-modules/vpc/aws"
  version = "~> 6.0"

  name = local.aws_name
  cidr = var.vpc_cidr
  azs  = local.azs

  private_subnets = [for i, _ in local.azs : cidrsubnet(var.vpc_cidr, 4, i)]
  public_subnets  = [for i, _ in local.azs : cidrsubnet(var.vpc_cidr, 8, 48 + i)]

  # One NAT gateway, not one per AZ: this is a dev cluster.
  enable_nat_gateway = true
  single_nat_gateway = true

  public_subnet_tags  = { "kubernetes.io/role/elb" = 1 }
  private_subnet_tags = { "kubernetes.io/role/internal-elb" = 1 }
}

# Image layers (ECR serves them from S3) and other S3 traffic from the
# nodes skip the NAT gateway, which charges per GB.
resource "aws_vpc_endpoint" "s3" {
  vpc_id            = module.vpc.vpc_id
  service_name      = "com.amazonaws.${var.region}.s3"
  vpc_endpoint_type = "Gateway"
  route_table_ids   = module.vpc.private_route_table_ids
}

module "eks" {
  source  = "terraform-aws-modules/eks/aws"
  version = "~> 21.0"

  name               = local.aws_name
  kubernetes_version = var.kubernetes_version

  vpc_id     = module.vpc.vpc_id
  subnet_ids = module.vpc.private_subnets

  # The API is always reachable privately, which is how the cluster's VPN
  # reaches it; the public endpoint is open only until a machine has joined.
  endpoint_private_access      = true
  endpoint_public_access       = var.endpoint_public_access
  endpoint_public_access_cidrs = var.endpoint_public_access_cidrs

  # The admin entry, like the KMS key's administrators, is admin_role, not
  # whoever runs this apply, so another person's `cluster up` cannot take it
  # over. It keeps the module's "cluster_creator" key, where k8scmdr reads
  # the role of a cluster made before admin_role existed.
  enable_cluster_creator_admin_permissions = false
  kms_key_administrators                   = [local.admin_role]

  # spec.access.roles: more IAM roles, such as CI's, as cluster-admin.
  # Which sandboxes each may change is the ownership policy's business.
  # EKS allows one entry per principal, so the admin role is not repeated.
  access_entries = merge(
    { cluster_creator = local.admin_entry },
    { for arn in var.access_roles : arn => merge(local.admin_entry, { principal_arn = arn }) if arn != local.admin_role },
  )

  # The audit log alone (who changed what, on a cluster several people
  # share), kept a week. The module's default adds the api and
  # authenticator logs and keeps all three 90 days.
  enabled_log_types                      = ["audit"]
  cloudwatch_log_group_retention_in_days = 7

  # Each add-on stays at the version recorded for the cluster (see
  # addon_versions); without one the module picks the newest on every apply.
  addons = {
    coredns = {
      addon_version = lookup(var.addon_versions, "coredns", null)
      # k8scmdr adds a block to the Corefile (platform/poddns.go); an update
      # with the default OVERWRITE would drop it.
      resolve_conflicts_on_update = "PRESERVE"
    }
    kube-proxy = { addon_version = lookup(var.addon_versions, "kube-proxy", null) }
    # Enforce NetworkPolicy (the VPC CNI's node agent; EKS runs the
    # controller). Off by default in EKS, which accepts every policy and
    # silently ignores it, so a sandbox's isolation would be fiction.
    vpc-cni = {
      addon_version        = lookup(var.addon_versions, "vpc-cni", null)
      before_compute       = true
      configuration_values = jsonencode({ enableNetworkPolicy = "true" })
    }
    eks-pod-identity-agent = {
      addon_version  = lookup(var.addon_versions, "eks-pod-identity-agent", null)
      before_compute = true
    }

    # Volumes for the platform (Zot) and core services. The default
    # StorageClass is gp3; volumes carry the cluster's tags.
    aws-ebs-csi-driver = {
      addon_version = lookup(var.addon_versions, "aws-ebs-csi-driver", null)
      pod_identity_association = [{
        role_arn        = module.ebs_csi_pod_identity.iam_role_arn
        service_account = "ebs-csi-controller-sa"
      }]
      configuration_values = jsonencode({
        defaultStorageClass = { enabled = true }
        controller          = { extraVolumeTags = local.tags }
      })
    }
  }

  eks_managed_node_groups = {
    for ng in var.node_groups : ng.name => {
      ami_type = "AL2023_ARM_64_STANDARD"
      # Keep the AMI the group was created with. The module's default moves
      # to the newest release on every apply, which replaces every node.
      use_latest_ami_release_version = false

      # One AZ unless spec says two: core services and the registry keep
      # their data on EBS volumes, which cannot follow a pod to another
      # zone, so with two each zone needs a node (min >= 2).
      subnet_ids     = slice(module.vpc.private_subnets, 0, ng.zones)
      instance_types = ng.instance_types
      capacity_type  = ng.spot ? "SPOT" : "ON_DEMAND"
      min_size       = ng.min
      max_size       = ng.max
      desired_size   = ng.min

      # Only set when asked: an empty map leaves the launch template as it
      # was, so existing groups are not replaced.
      block_device_mappings = ng.disk_size == 0 ? {} : {
        xvda = {
          device_name = "/dev/xvda"
          ebs = {
            volume_size           = ng.disk_size
            volume_type           = "gp3"
            encrypted             = true
            delete_on_termination = true
          }
        }
      }

      # default_tags never reach a launch template's tag_specifications, so
      # without this the instances, volumes and ENIs would be untagged.
      launch_template_tags = local.tags

      cloudinit_pre_nodeadm = [
        {
          content_type = "application/node.eks.aws"
          content      = local.nodeadm_config
        },
        {
          content_type = "text/x-shellscript; charset=\"us-ascii\""
          content      = local.hosts_toml_script
        },
      ]
    }
  }
}

module "ebs_csi_pod_identity" {
  source  = "terraform-aws-modules/eks-pod-identity/aws"
  version = "~> 2.0"

  name                      = "${local.aws_name}-ebs-csi"
  attach_aws_ebs_csi_policy = true
}

# DNS-01 for the wildcard certificate. Only the Issuer in k8scmdr-system can
# use this role: cert-manager assumes it with a token for the k8scmdr-acme
# service account there, so an Issuer in any other namespace gets no AWS
# access. It may write only the TXT record that proves *.<domain>, since
# several clusters may share the zone. Created once the zone exists in
# Route53. An exact name: the platform chart's Issuer names it.
resource "aws_iam_role" "acme" {
  count = var.hosted_zone_id == "" ? 0 : 1

  name               = "${local.aws_name}-acme"
  assume_role_policy = data.aws_iam_policy_document.acme_trust[0].json
}

data "aws_iam_policy_document" "acme_trust" {
  count = var.hosted_zone_id == "" ? 0 : 1

  statement {
    actions = ["sts:AssumeRoleWithWebIdentity"]
    principals {
      type        = "Federated"
      identifiers = [module.eks.oidc_provider_arn]
    }
    condition {
      test     = "StringEquals"
      variable = "${module.eks.oidc_provider}:sub"
      values   = ["system:serviceaccount:k8scmdr-system:k8scmdr-acme"]
    }
    condition {
      test     = "StringEquals"
      variable = "${module.eks.oidc_provider}:aud"
      values   = ["sts.amazonaws.com"]
    }
  }
}

resource "aws_iam_role_policy" "acme" {
  count = var.hosted_zone_id == "" ? 0 : 1

  name   = "route53-dns01"
  role   = aws_iam_role.acme[0].id
  policy = data.aws_iam_policy_document.acme[0].json
}

data "aws_iam_policy_document" "acme" {
  count = var.hosted_zone_id == "" ? 0 : 1

  statement {
    sid       = "GetChange"
    actions   = ["route53:GetChange"]
    resources = ["arn:aws:route53:::change/*"]
  }
  statement {
    sid       = "FindZone"
    actions   = ["route53:ListHostedZonesByName"]
    resources = ["*"]
  }
  statement {
    sid       = "ListRecords"
    actions   = ["route53:ListResourceRecordSets"]
    resources = ["arn:aws:route53:::hostedzone/${var.hosted_zone_id}"]
  }
  statement {
    sid       = "ChallengeRecordOnly"
    actions   = ["route53:ChangeResourceRecordSets"]
    resources = ["arn:aws:route53:::hostedzone/${var.hosted_zone_id}"]
    condition {
      test     = "ForAllValues:StringEquals"
      variable = "route53:ChangeResourceRecordSetsNormalizedRecordNames"
      values   = ["_acme-challenge.${lower(trimsuffix(var.domain, "."))}"]
    }
    condition {
      test     = "ForAllValues:StringEquals"
      variable = "route53:ChangeResourceRecordSetsRecordTypes"
      values   = ["TXT"]
    }
  }
}

# spec.eks.podIdentities: a role per entry that only its one service account
# can assume, with S3 access to the buckets it names and nothing else. An
# exact name, not a prefix: a prefix is capped at 38 characters.
module "pod_identity" {
  source   = "terraform-aws-modules/eks-pod-identity/aws"
  version  = "~> 2.0"
  for_each = { for p in var.pod_identities : p.name => p }

  name            = "${local.aws_name}-${each.key}"
  use_name_prefix = false

  # Only EKS acting for this cluster may assume it (confused deputy).
  trust_policy_conditions = [
    { test = "StringEquals", variable = "aws:SourceAccount", values = [var.account_id] },
    { test = "ArnEquals", variable = "aws:SourceArn", values = [module.eks.cluster_arn] },
  ]

  attach_custom_policy = true
  policy_statements = concat(
    [
      {
        sid       = "ListBuckets"
        actions   = ["s3:ListBucket", "s3:GetBucketLocation"]
        resources = [for b in concat(each.value.s3_read, each.value.s3_read_write) : "arn:aws:s3:::${b}"]
      },
      {
        sid       = "ReadObjects"
        actions   = ["s3:GetObject"]
        resources = [for b in concat(each.value.s3_read, each.value.s3_read_write) : "arn:aws:s3:::${b}/*"]
      },
    ],
    length(each.value.s3_read_write) == 0 ? [] : [
      {
        sid       = "WriteObjects"
        actions   = ["s3:PutObject", "s3:DeleteObject", "s3:AbortMultipartUpload"]
        resources = [for b in each.value.s3_read_write : "arn:aws:s3:::${b}/*"]
      },
    ],
  )

  associations = {
    (each.key) = {
      cluster_name    = module.eks.cluster_name
      namespace       = each.value.namespace
      service_account = each.value.service_account
    }
  }
}

# spec.operators.externalSecrets: external-secrets reads this cluster's
# secrets and parameters, and nothing else in the account, through EKS Pod
# Identity (no keys, no OIDC provider). Only names k8scmdr/<cluster>/… are
# readable. The stores in the cluster name no credentials, so the AWS SDK's
# default chain finds the association's.
module "external_secrets_pod_identity" {
  source  = "terraform-aws-modules/eks-pod-identity/aws"
  version = "~> 2.0"
  count   = var.external_secrets ? 1 : 0

  name            = "${local.aws_name}-external-secrets"
  use_name_prefix = length("${local.aws_name}-external-secrets-") <= local.max_name_prefix

  # The module builds a policy from policy_statements but attaches it only
  # with this set; without it the role can read nothing.
  attach_custom_policy = true
  policy_statements = [
    {
      sid       = "ReadClusterSecrets"
      actions   = ["secretsmanager:GetSecretValue", "secretsmanager:DescribeSecret", "secretsmanager:ListSecretVersionIds"]
      resources = ["arn:aws:secretsmanager:${var.region}:${var.account_id}:secret:k8scmdr/${var.name}/*"]
    },
    {
      sid       = "ReadClusterParameters"
      actions   = ["ssm:GetParameter", "ssm:GetParameters"]
      resources = ["arn:aws:ssm:${var.region}:${var.account_id}:parameter/k8scmdr/${var.name}/*"]
    },
  ]

  associations = {
    external-secrets = {
      cluster_name    = module.eks.cluster_name
      namespace       = "external-secrets"
      service_account = "external-secrets"
    }
  }
}

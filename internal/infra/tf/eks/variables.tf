variable "name" {
  description = "Cluster name from the Cluster spec. AWS resources are named k8scmdr-<name>."
  type        = string
}

variable "region" {
  type = string
}

variable "account_id" {
  description = "spec.aws.accountId. The provider refuses any other account."
  type        = string
}

variable "tags" {
  description = "Tags for every resource, resolved by k8scmdr from config defaults and spec.aws.tags."
  type        = map(string)
  default     = {}
}

variable "kubernetes_version" {
  type = string
}

variable "vpc_cidr" {
  description = "CIDR for a new VPC. Ignored when vpc_id is set."
  type        = string
  default     = "10.60.0.0/16"
}

variable "vpc_id" {
  description = "Existing VPC to use instead of creating one. Not supported yet."
  type        = string
  default     = ""

  validation {
    condition     = var.vpc_id == ""
    error_message = "Using an existing VPC is not supported yet; set network.create: true."
  }
}

variable "node_groups" {
  description = "EKS managed node groups, from spec.eks.nodeGroups. All arm64."
  type = list(object({
    name           = string
    instance_types = list(string)
    min            = number
    max            = number
    spot           = bool
    zones          = number
    disk_size      = optional(number, 0) # GiB; 0 keeps the AMI's root volume
  }))
}

variable "endpoint_public_access_cidrs" {
  description = "Who may reach the public API endpoint."
  type        = list(string)
}

variable "registry_host" {
  description = "The registry name images are pushed to, e.g. registry.<cluster>.<zone>. Nodes pull it from registry_mirror."
  type        = string
}

variable "registry_mirror" {
  description = "Where each node's containerd actually pulls registry_host from."
  type        = string
  default     = "http://localhost:30500"
}

variable "owner" {
  type = string
}

variable "hosted_zone_id" {
  description = "Route53 zone for dns.zone, found by k8scmdr. Empty until the zone is delegated; then cert-manager gets DNS-01 access to it."
  type        = string
  default     = ""
}

variable "endpoint_public_access" {
  description = "Open the public API endpoint to endpoint_public_access_cidrs. k8scmdr closes it once the API answers through the cluster's VPN."
  type        = bool
  default     = true
}

variable "external_secrets" {
  description = "spec.operators.externalSecrets: create the IAM role and Pod Identity association external-secrets uses to read k8scmdr/<name>/* in Secrets Manager and Parameter Store."
  type        = bool
  default     = false
}

variable "pod_identities" {
  description = "spec.eks.podIdentities: an IAM role and Pod Identity association per entry, with S3 access to the named buckets only."
  type = list(object({
    name            = string
    namespace       = string
    service_account = string
    s3_read         = list(string)
    s3_read_write   = list(string)
  }))
  default = []
}

variable "access_roles" {
  description = "IAM role ARNs, besides admin_role, that reach the cluster's API (spec.access.roles)."
  type        = list(string)
  default     = []
}

variable "admin_role" {
  description = "The IAM role ARN with the cluster's admin access entry, as recorded from the admin_role output. Empty on a cluster's first apply: the role running it."
  type        = string
  default     = ""
}

variable "addon_versions" {
  description = "EKS add-on name to version, as recorded from the addon_versions output. An add-on not listed gets the newest version for kubernetes_version."
  type        = map(string)
  default     = {}
}

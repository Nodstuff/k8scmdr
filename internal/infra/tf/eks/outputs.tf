output "cluster_name" {
  value = module.eks.cluster_name
}

output "cluster_endpoint" {
  value = module.eks.cluster_endpoint
}

output "cluster_ca" {
  value = module.eks.cluster_certificate_authority_data
}

output "vpc_id" {
  value = module.vpc.vpc_id
}

output "admin_role" {
  description = "The IAM role with the cluster's admin access entry. k8scmdr records it and passes it back as admin_role."
  value       = local.admin_role
}

output "addon_versions" {
  description = "Each EKS add-on's version. k8scmdr records them and passes them back as addon_versions."
  value       = { for name, a in module.eks.cluster_addons : name => a.addon_version }
}

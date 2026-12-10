terraform {
  required_version = ">= 1.10" # S3 native state locking (use_lockfile)

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = ">= 6.0"
    }
  }

  # Filled in by k8scmdr at init time: bucket, key, region, use_lockfile.
  backend "s3" {}
}

provider "aws" {
  region = var.region

  # Refuse to touch any account but the one in spec.aws.accountId.
  allowed_account_ids = [var.account_id]

  default_tags {
    tags = local.tags
  }
}

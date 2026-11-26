terraform {
  # Works with Terraform >= 1.13 and OpenTofu >= 1.13 (constitution Principle VI;
  # docs/decisions.md, "One Terraform and OpenTofu floor").
  required_version = ">= 1.13"
  required_providers {
    google = {
      source = "hashicorp/google"
      # The modules' highest floor: 7.33 (modules/gcp-platform, deletion_policy).
      version = ">= 7.33, < 8.0"
    }
    random = {
      source  = "hashicorp/random"
      version = ">= 3.7, < 4.0"
    }
    time = {
      source  = "hashicorp/time"
      version = ">= 0.13, < 1.0"
    }
  }

  # Local state is for trying the platform out. For real use, keep state in a
  # bucket the platform's identities can't read, for example:
  #
  #   backend "gcs" {
  #     bucket = "<a bucket in another project, or one only the deployer can read>"
  #     prefix = "specplan/gcp"
  #   }
  #
  # The state holds no secret values (FR-053), but it does describe every
  # identity and grant, so treat it as sensitive.
}

provider "google" {
  project = var.project_id
  region  = var.region
  # Labels on every resource that supports them (FR-056).
  default_labels = local.labels
}

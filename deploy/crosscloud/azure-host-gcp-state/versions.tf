terraform {
  # Works with Terraform >= 1.13 and OpenTofu >= 1.13 (constitution Principle VI;
  # docs/decisions.md, "One Terraform and OpenTofu floor").
  required_version = ">= 1.13"
  required_providers {
    google = {
      source  = "hashicorp/google"
      version = ">= 7.33, < 8.0"
    }
    azuread = {
      source  = "hashicorp/azuread"
      version = ">= 3.10, < 4.0"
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

  # Local state is for trying it out. For real use, keep state in a bucket you
  # control (see deploy/gcp/versions.tf). The state holds no secret: the
  # audience application has no secret or certificate, and the service accounts
  # have no keys.
}

provider "google" {
  project        = var.crosscloud_inputs.project_id
  default_labels = local.labels
}

provider "azuread" {
  tenant_id = var.crosscloud_inputs.tenant_id
}

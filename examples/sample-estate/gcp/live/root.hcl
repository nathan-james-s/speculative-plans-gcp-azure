# Settings shared by the Terragrunt units under live/. Every unit keeps its state
# in the sample bucket under its workspace's prefix: payments-dev/<unit> or
# network-prod/<unit>, which deploy/gcp registers to those two workspaces. The
# bucket and project names below are placeholders: replace them in a copy with
# the `substitutions` of deploy/gcp's sample_estate output (README.md).
remote_state {
  backend  = "gcs"
  generate = { path = "backend.tf", if_exists = "overwrite_terragrunt" }
  config = {
    bucket = "SAMPLE_STATE_BUCKET"
    prefix = path_relative_to_include()
  }
}

# Exactly the versions in the runner image's provider mirror
# (images/runner/providers.hcl); runners can't download any other.
generate "provider" {
  path      = "provider.tf"
  if_exists = "overwrite_terragrunt"
  contents  = <<-EOF
    terraform {
      required_providers {
        google = {
          source  = "hashicorp/google"
          version = "8.12.0"
        }
      }
    }

    provider "google" {
      project = "SAMPLE_PROJECT_ID"
      region  = "us-central1"
    }
  EOF
}

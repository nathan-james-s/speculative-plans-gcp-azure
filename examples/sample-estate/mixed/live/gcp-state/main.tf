# A unit whose state is in Cloud Storage. On an Azure-hosted platform the runner
# reaches it with the workspace's GCP plan identity through workload identity
# federation (deploy/crosscloud/azure-host-gcp-state); on a GCP-hosted one, with
# the workspace's service account.
#
# MIXED_STATE_BUCKET, MIXED_PREFIX, and MIXED_PROJECT_ID are placeholders:
# replace them in a copy (README.md). Backend settings must be literals.
terraform {
  backend "gcs" {
    bucket = "MIXED_STATE_BUCKET"
    prefix = "MIXED_PREFIX/gcp-state"
  }
  # Exactly the version in the runner image's provider mirror
  # (images/runner/providers.hcl); runners can't download any other.
  required_providers {
    google = {
      source  = "hashicorp/google"
      version = "8.12.0"
    }
  }
}

provider "google" {
  project = "MIXED_PROJECT_ID"
}

# marker_id is random at apply and recorded only in this unit's state: a plan
# that shows "No changes" for it read the state for real.
resource "terraform_data" "marker" {
  input = "gcp"
}

# A real Google read during refresh: proves the provider, not only the backend,
# uses the federated identity (storage.buckets.get from the plan-reader role).
data "google_storage_bucket" "state" {
  name = "MIXED_STATE_BUCKET"
}

output "marker_id" {
  value = terraform_data.marker.id
}

output "state_bucket_location" {
  value = data.google_storage_bucket.state.location
}

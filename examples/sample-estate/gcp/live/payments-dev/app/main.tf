# A plain OpenTofu root (no terragrunt.hcl) holding the planted secret in its
# state:
#   - terraform_data.db: the database password under a sensitivity mask;
#   - terraform_data.legacy: a base64 copy of it with no mask, from an older
#     revision the apply identity applied (with legacy_token set). This revision
#     no longer sets it, so every plan destroys legacy, and the plan data shows
#     the copy. Neither form may ever reach a caller.
#   - random_password.vault: a secret that exists only in state (below).
# It also manages a real service account, so a plan refreshes it with the
# workspace's plan-reader role.
terraform {
  required_providers {
    google = {
      source  = "hashicorp/google"
      version = "8.12.0" # the version in the runner image's provider mirror
    }
    random = {
      source  = "hashicorp/random"
      version = "3.9.1" # the version in the runner image's provider mirror
    }
  }
  backend "gcs" {
    bucket = "SAMPLE_STATE_BUCKET"
    prefix = "payments-dev/app"
  }
}

provider "google" {
  project = "SAMPLE_PROJECT_ID"
  region  = "us-central1"
}

# Loaded by the runner from the workspace's third-party credential mapping
# (TF_VAR_DB_PASSWORD = <name>-sample-db-password in Secret Manager).
variable "DB_PASSWORD" {
  type      = string
  sensitive = true
}

variable "db_name" {
  type    = string
  default = "orders"
}

variable "legacy_token" {
  type    = string
  default = null
}

resource "google_service_account" "app" {
  account_id   = "specplan-sample-app"
  display_name = "specplan sample app"
  description  = "Sample workload identity in the specplan sample estate."
}

resource "terraform_data" "db" {
  input = {
    name     = var.db_name
    password = var.DB_PASSWORD
  }
}

resource "terraform_data" "legacy" {
  count = var.legacy_token == null ? 0 : 1
  input = var.legacy_token
}

output "conn" {
  value     = "postgres://app:${var.DB_PASSWORD}@${var.db_name}"
  sensitive = true
}

output "service_account" {
  value = google_service_account.app.email
}

# A secret that exists only in state: the apply generates it, and nothing ever
# passes it to a plan as a variable or environment value, so the runner's scrub
# of the secrets it loaded can't know it. Only the handling of sensitive values
# in plan data keeps it out of every output (tests/conformance/secrets_test.go).
resource "random_password" "vault" {
  length  = 40
  special = false
}

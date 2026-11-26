# A plain OpenTofu root holding the planted secret in its state:
#   - terraform_data.db: the database password under a sensitivity mask;
#   - terraform_data.legacy: a base64 copy of it with no mask, from an older
#     revision the apply identity applied (with legacy_token set). This
#     revision no longer sets it, so every plan destroys legacy, and the plan
#     data shows the copy. Neither form may ever reach a caller.
#   - random_password.vault: a secret that exists only in state (below).
# It also manages a real Azure resource, so a plan refreshes it with the plan
# identity's Reader role.
#
# REPLACE_WITH_STATE_ACCOUNT: see ../../root.hcl.
terraform {
  required_providers {
    azurerm = {
      source  = "hashicorp/azurerm"
      version = "5.14.0" # the version in the runner image's provider mirror
    }
    random = {
      source  = "hashicorp/random"
      version = "3.9.1" # the version in the runner image's provider mirror
    }
  }
  backend "azurerm" {
    storage_account_name = "REPLACE_WITH_STATE_ACCOUNT"
    container_name       = "tfstate"
    key                  = "payments-dev/app/terraform.tfstate"
    use_azuread_auth     = true
  }
}

# The subscription comes from ARM_SUBSCRIPTION_ID: the runner sets it, and so
# does the apply identity's pipeline.
provider "azurerm" {
  features {}
  resource_provider_registrations = "none"
}

# Loaded by the runner from the workspace's third-party credential mapping
# (TF_VAR_DB_PASSWORD = payments-db-password). Upper case because deploy/azure
# accepts only upper-case environment variable names in that mapping.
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

data "azurerm_resource_group" "workload" {
  name = "rg-specplan-estate-workload"
}

resource "azurerm_user_assigned_identity" "app" {
  name                = "id-estate-app"
  resource_group_name = data.azurerm_resource_group.workload.name
  location            = data.azurerm_resource_group.workload.location
  tags = {
    app  = "specplan"
    tier = "orders"
  }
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

# A secret that exists only in state: the apply generates it, and nothing ever
# passes it to a plan as a variable or environment value, so the runner's scrub
# of the secrets it loaded can't know it. Only the handling of sensitive values
# in plan data keeps it out of every output (tests/conformance/secrets_test.go).
resource "random_password" "vault" {
  length  = 40
  special = false
}

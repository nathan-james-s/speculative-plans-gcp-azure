# The Azure sample estate as its own root, beside a deploy/azure applied with
# deploy_sample_estate = false. This is how the deploy test and the conformance
# suite stand it up (with conformance = true, which deploy/azure can't do: the
# test callers' object IDs are only known after they exist). For the quickstart,
# deploy/azure's own deploy_sample_estate = true (off by default) is simpler.
#
# Apply it before deploy/azure: the platform's workspaces name its state account,
# which must exist when the platform is planned. Then apply the units in live/ as
# the apply identity (see modules/sample-estate-azure/README.md).

terraform {
  required_version = ">= 1.13"
  required_providers {
    azurerm = {
      source  = "hashicorp/azurerm"
      version = ">= 5.14, < 6.0"
    }
    azuread = {
      source  = "hashicorp/azuread"
      version = ">= 3.10, < 4.0"
    }
    random = {
      source  = "hashicorp/random"
      version = ">= 3.7, < 4.0"
    }
  }
}

variable "subscription_id" {
  type = string
}

variable "tenant_id" {
  type = string
}

variable "location" {
  type = string
}

variable "name" {
  type    = string
  default = "specplan"
}

variable "developers" {
  description = "Principals (entra:<object id>) who may plan the primary workspace."
  type        = list(string)
  default     = []
}

variable "apply_principals" {
  description = "Extra object IDs that may apply the units (for example your own)."
  type        = list(string)
  default     = []
}

variable "conformance" {
  description = "Create the conformance suite's test issuer and identities, and add the workspace estate-reader (read scope: the whole subscription) to the workspaces output for the read-scope attacks."
  type        = bool
  default     = false
}

variable "warm_runner" {
  description = "Turn on the primary workspace's warm runner in the workspaces output (a fixed monthly cost, docs/cost.md)."
  type        = bool
  default     = false
}

variable "tags" {
  type    = map(string)
  default = {}
}

provider "azurerm" {
  subscription_id                 = var.subscription_id
  tenant_id                       = var.tenant_id
  storage_use_azuread             = true
  resource_provider_registrations = "none"
  resource_providers_to_register = [
    "Microsoft.ManagedIdentity",
    "Microsoft.OperationalInsights",
    "Microsoft.Insights",
    "Microsoft.Storage",
  ]
  features {
    log_analytics_workspace {
      permanently_delete_on_destroy = true
    }
    resource_group {
      # The units' resources are removed by destroying the units first; this
      # catches a forgotten one.
      prevent_deletion_if_contains_resources = true
    }
  }
}

provider "azuread" {
  tenant_id = var.tenant_id
}

module "estate" {
  source = "../../../modules/sample-estate-azure"

  name             = var.name
  subscription_id  = var.subscription_id
  location         = var.location
  developers       = var.developers
  apply_principals = var.apply_principals
  conformance      = var.conformance
  warm_runner      = var.warm_runner
  tags             = merge(var.tags, { "managed-by" = "terraform" })
}

output "state" {
  value = module.estate.state
}

output "workload_resource_group" {
  value = module.estate.workload_resource_group
}

output "apply_identity" {
  value = module.estate.apply_identity
}

output "planted_secret" {
  value     = module.estate.planted_secret
  sensitive = true
}

output "planted_secret_name" {
  value = module.estate.planted_secret_name
}

output "access_logs" {
  value = module.estate.access_logs
}

output "workspaces" {
  description = "Paste into deploy/azure's workspaces variable."
  value       = module.estate.workspaces
}

output "substitutions" {
  value = module.estate.substitutions
}

output "conformance" {
  value = module.estate.conformance
}

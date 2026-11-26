# The read-only state grant for azurerm state, as one definition: the role and
# the ABAC condition for a state location's prefix. modules/azure-workspace
# (state in the platform's subscription) and deploy/crosssub/azure-state
# (state in another subscription) both take them from here, so a plan identity
# holds the same grant wherever its state is. It creates nothing.
#
# Storage Blob Data Reader has blobs/read only: no lease (which needs
# blobs/write), no write, no delete, so no lock and no state write (R18,
# Principle I). A whole container (an empty prefix) has no condition. A prefix
# adds one: blob reads under the prefix, and list requests whose prefix is
# under it. `tofu init` lists blobs with prefix <key>env: to find workspaces,
# and a list request has no blob path, so a path-only condition breaks init
# (docs/spikes/azure-readonly-plan.md).

terraform {
  required_version = ">= 1.13"
}

variable "prefixes" {
  description = "State location prefixes: empty (the whole container) or ending in \"/\", with no leading \"/\", \"..\", quotes, or backslashes (each is written into a condition between single quotes)."
  type        = list(string)
  default     = []
  nullable    = false
  validation {
    condition = alltrue([for p in var.prefixes :
      (p == "" || endswith(p, "/")) && !startswith(p, "/") && !strcontains(p, "..") && !can(regex("['\\\\]", p))
    ])
    error_message = "prefixes: each is empty or ends in \"/\", with no leading \"/\", \"..\", quotes, or backslashes."
  }
}

locals {
  c = "Microsoft.Storage/storageAccounts/blobServices/containers"
}

output "role" {
  description = "The built-in role every state grant uses."
  value       = "Storage Blob Data Reader"
}

output "conditions" {
  description = "Per prefix: the ABAC condition (version 2.0) of its grant, or null for an empty prefix (the whole container)."
  value = { for p in distinct(var.prefixes) : p => p == "" ? null : <<-EOT
    (
     (
      !(ActionMatches{'${local.c}/blobs/read'} AND NOT SubOperationMatches{'Blob.List'})
     )
     OR
     (
      @Resource[${local.c}/blobs:path] StringStartsWith '${p}'
     )
    )
    AND
    (
     (
      !(ActionMatches{'${local.c}/blobs/read'} AND SubOperationMatches{'Blob.List'})
     )
     OR
     (
      @Request[${local.c}/blobs:prefix] StringStartsWith '${p}'
     )
    )
  EOT
  }
}

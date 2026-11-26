variable "crosscloud_inputs" {
  description = "The crosscloud_inputs output of deploy/gcp, unchanged: the deployment's name, azure_state, and each workspace with azurerm state (its service account's unique ID, the federation subject, and its azurerm state locations)."
  type = object({
    name = string
    azure_state = object({
      tenant_id       = string
      subscription_id = string
    })
    workspaces = map(object({
      subject         = string
      service_account = string
      state_locations = list(object({
        account   = string
        container = string
        prefix    = string
      }))
    }))
  })

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{1,14}[a-z0-9]$", var.crosscloud_inputs.name))
    error_message = "crosscloud_inputs.name: the deployment's name (3-16 lowercase letters, digits, and hyphens)."
  }
  validation {
    condition = (
      can(regex("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$", var.crosscloud_inputs.azure_state.tenant_id)) &&
      can(regex("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$", var.crosscloud_inputs.azure_state.subscription_id))
    )
    error_message = "crosscloud_inputs.azure_state: tenant_id and subscription_id are lowercase GUIDs. Set azure_state in deploy/gcp first."
  }
  validation {
    condition     = alltrue([for ws, w in var.crosscloud_inputs.workspaces : can(regex("^[a-z0-9][a-z0-9-]{1,38}[a-z0-9]$", ws))])
    error_message = "crosscloud_inputs.workspaces: workspace names use lowercase letters, digits, and hyphens, 3-40 characters."
  }
  # The subject is a service account's unique ID: Google puts it in the ID
  # token's sub claim. An email or a name would never match.
  validation {
    condition     = alltrue([for w in values(var.crosscloud_inputs.workspaces) : can(regex("^[0-9]{10,30}$", w.subject))])
    error_message = "crosscloud_inputs.workspaces: each subject must be the service account's numeric unique ID."
  }
  validation {
    condition = alltrue(flatten([for w in values(var.crosscloud_inputs.workspaces) : [for l in w.state_locations :
      can(regex("^[a-z0-9]{3,24}$", l.account)) && can(regex("^[a-z0-9](?:[a-z0-9]|-[a-z0-9]){2,62}$", l.container)) &&
      !can(regex("['\\\\]", l.prefix)) && !startswith(l.prefix, "/") && !strcontains(l.prefix, "..") &&
      (l.prefix == "" || endswith(l.prefix, "/"))
    ]]))
    error_message = "crosscloud_inputs.workspaces: each azurerm location needs a valid account and container, and its prefix is empty (the whole container) or ends in \"/\", with no leading \"/\", \"..\", quotes, or backslashes."
  }
  validation {
    # No two workspaces' locations overlap: neither prefix may start with the
    # other in the same container (an empty prefix is the whole container).
    condition = alltrue(flatten([
      for i, a in flatten([for ws, w in var.crosscloud_inputs.workspaces : [for l in w.state_locations : merge(l, { ws = ws })]]) : [
        for j, b in flatten([for ws, w in var.crosscloud_inputs.workspaces : [for l in w.state_locations : merge(l, { ws = ws })]]) :
        i >= j || a.account != b.account || a.container != b.container ||
        !(startswith(a.prefix, b.prefix) || startswith(b.prefix, a.prefix))
      ]
    ]))
    error_message = "crosscloud_inputs.workspaces: two azurerm state locations overlap (same account and container, and one prefix starts with the other)."
  }
}

variable "subscription_id" {
  description = "The Azure subscription to create the plan identities in. The state storage accounts must be in it too."
  type        = string
  validation {
    condition     = can(regex("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$", var.subscription_id))
    error_message = "subscription_id is a lowercase GUID."
  }
}

variable "location" {
  description = "Azure region of the plan identities' resource group."
  type        = string
}

variable "read_scopes" {
  description = "Per workspace: Azure scopes its plan identity may read for refresh (Reader), as subscription IDs or /subscriptions/<id>[/resourceGroups/<name>]. Default none."
  type        = map(list(string))
  default     = {}
  validation {
    condition = alltrue(flatten([for s in values(var.read_scopes) : [for x in s :
      can(regex("^[0-9a-fA-F-]{36}$", x)) || can(regex("^/subscriptions/[0-9a-fA-F-]{36}(/resourceGroups/[^/]+)?$", x))
    ]]))
    error_message = "read_scopes: subscription IDs or /subscriptions/<id>[/resourceGroups/<name>] scopes."
  }
}

variable "extra_read_actions" {
  description = "Per workspace: extra read actions for its plan identity, from the shared allowlist (modules/read-actions): control-plane actions ending in /read. Default none."
  type        = map(list(string))
  default     = {}
}

variable "tags" {
  description = "Added to every resource, with app and managed-by set by the root."
  type        = map(string)
  default     = {}
}

variable "rbac_propagation_seconds" {
  description = "How long the apply waits after the role assignments, so a plan started right after it finds them in effect."
  type        = number
  default     = 60
}

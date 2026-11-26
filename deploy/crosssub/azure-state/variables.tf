variable "subscription_id" {
  description = "The subscription that holds the state storage accounts, where this root grants the reads. Not the platform's own subscription: deploy/azure grants those itself."
  type        = string
  validation {
    condition     = can(regex("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$", var.subscription_id))
    error_message = "subscription_id is a lowercase GUID."
  }
}

variable "tenant_id" {
  description = "The platform's Entra tenant (deploy/azure's crosssub_inputs.<subscription>.tenant_id). The plan identities live there, and this subscription must be in the same tenant: a managed identity can't be granted a role in another tenant's subscription."
  type        = string
  validation {
    condition     = can(regex("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$", var.tenant_id))
    error_message = "tenant_id is a lowercase GUID."
  }
}

variable "platform_subscription_id" {
  description = "The platform's subscription (deploy/azure's crosssub_inputs.<subscription>.platform_subscription_id). Used only to refuse applying this root there."
  type        = string
  validation {
    condition     = can(regex("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$", var.platform_subscription_id))
    error_message = "platform_subscription_id is a lowercase GUID."
  }
}

variable "workspace_identities" {
  description = "deploy/azure's workspace_identities output, unchanged (only each workspace's principal_id is read): the plan identities to grant."
  type = map(object({
    principal_id = string
  }))
  validation {
    condition     = alltrue([for ws, w in var.workspace_identities : can(regex("^[a-z0-9][a-z0-9-]{1,38}[a-z0-9]$", ws)) && can(regex("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$", w.principal_id))])
    error_message = "workspace_identities: workspace names (lowercase letters, digits, and hyphens, 3-40 characters) to principal IDs (lowercase GUIDs). Pass deploy/azure's workspace_identities output."
  }
}

variable "state_locations" {
  description = "Per workspace, its azurerm state locations in this subscription: { account, container, prefix }. deploy/azure's crosssub_inputs.<this subscription>.state_locations lists the ones the platform registered; a location registered there but not granted here can't be planned, and one granted here but not registered there is never used."
  type = map(list(object({
    account   = string
    container = string
    prefix    = optional(string, "")
  })))
  # A prefix is written into an ABAC condition between single quotes, and is
  # empty (the whole container) or ends in "/": the condition matches blob
  # names by string prefix, so "payments" would also cover "payments-old/".
  validation {
    condition = alltrue(flatten([for locs in values(var.state_locations) : [for l in locs :
      can(regex("^[a-z0-9]{3,24}$", l.account)) && can(regex("^[a-z0-9](?:[a-z0-9]|-[a-z0-9]){2,62}$", l.container)) &&
      !can(regex("['\\\\]", l.prefix)) && !startswith(l.prefix, "/") && !strcontains(l.prefix, "..") &&
      (l.prefix == "" || endswith(l.prefix, "/"))
    ]]))
    error_message = "state_locations: each needs a valid account and container, and its prefix is empty (the whole container) or ends in \"/\", with no leading \"/\", \"..\", quotes, or backslashes."
  }
  # One workspace's state only, per plan identity (Principle IV): no two
  # locations overlap, in one workspace or across workspaces.
  validation {
    condition = alltrue(flatten([
      for i, a in flatten([for ws, locs in var.state_locations : [for l in locs : merge(l, { ws = ws })]]) : [
        for j, b in flatten([for ws, locs in var.state_locations : [for l in locs : merge(l, { ws = ws })]]) :
        i >= j || a.account != b.account || a.container != b.container ||
        !(startswith(a.prefix, b.prefix) || startswith(b.prefix, a.prefix))
      ]
    ]))
    error_message = "state_locations: two locations overlap (same account and container, and one prefix starts with the other; an empty prefix is the whole container). Give each workspace its own container or a prefix that neither starts nor is started by another's."
  }
}

variable "rbac_propagation_seconds" {
  description = "How long the apply waits after the role assignments, so a plan started right after it finds them in effect."
  type        = number
  default     = 60
}

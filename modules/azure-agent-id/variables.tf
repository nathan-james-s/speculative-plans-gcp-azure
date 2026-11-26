variable "name" {
  description = "The deployment's name prefix. Each workspace gets its own blueprint, <name>-<workspace>-blueprint, and one agent identity, <name>-<workspace>."
  type        = string
}

variable "workspaces" {
  description = "Every workspace of the deployment. Each gets exactly one agent identity."
  type        = set(string)
}

variable "sponsors" {
  description = "Workspace → sponsor, entra:<object id> of a user or a supported group (a Microsoft 365 group or a group with dynamic membership). Required for every workspace."
  type        = map(string)

  validation {
    condition = alltrue([for s in values(var.sponsors) :
      can(regex("^entra:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$", s))
    ])
    error_message = "sponsors: each sponsor is entra:<object id> (a lowercase GUID) of a user or a supported group; service principals and agent identities can't be sponsors."
  }
  validation {
    condition     = length(setsubtract(var.workspaces, keys(var.sponsors))) == 0
    error_message = "sponsors: every workspace needs a human sponsor. Missing: ${join(", ", sort(setsubtract(var.workspaces, keys(var.sponsors))))}."
  }
  validation {
    condition     = length(setsubtract(keys(var.sponsors), var.workspaces)) == 0
    error_message = "sponsors: ${join(", ", sort(setsubtract(keys(var.sponsors), var.workspaces)))} is not a workspace."
  }
}

variable "api" {
  description = "The Plan API's service principal (object_id) and the ID of its caller app role (caller_role_id), from modules/azure-platform's api_principal output. Each agent identity is assigned that role, without which Entra issues it no token for the API."
  type = object({
    object_id      = string
    caller_role_id = string
  })
}

variable "records" {
  description = "The platform's record table and the value to wait on before writing to it (modules/azure-platform outputs records_table_id and records_ready)."
  type = object({
    table_id = string
    ready    = string
  })
}

variable "tags" {
  description = "Written to the blueprint and the agent identities as key=value strings."
  type        = map(string)
  default     = {}
}

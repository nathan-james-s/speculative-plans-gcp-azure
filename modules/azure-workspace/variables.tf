variable "name" {
  description = "The platform's name prefix."
  type        = string
}

variable "workspace" {
  description = "Workspace name."
  type        = string
  validation {
    condition     = can(regex("^[a-z0-9][a-z0-9-]{1,38}[a-z0-9]$", var.workspace))
    error_message = "Workspace names use lowercase letters, digits, and hyphens, 3-40 characters."
  }
}

variable "config" {
  description = "The workspace entry from the root's workspaces variable."
  type = object({
    state_locations = list(object({
      backend   = string
      account   = optional(string)
      container = optional(string)
      bucket    = optional(string)
      prefix    = optional(string, "")
      # azurerm only: the subscription of the state account when it is not
      # the platform's. Nothing is granted for it here (main.tf).
      subscription_id = optional(string)
    }))
    read_scopes             = optional(list(string), [])
    developers              = optional(list(string), [])
    third_party_credentials = optional(map(string), {})
    extra_read_actions      = optional(list(string), [])
    run_timeout_minutes     = optional(number, 30)
  })

  validation {
    condition = alltrue([for l in var.config.state_locations :
      l.subscription_id == null || (l.backend == "azurerm" && can(regex("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$", l.subscription_id)))
    ])
    error_message = "config.state_locations: subscription_id is set only on an azurerm location, as a lowercase GUID."
  }

  # A prefix is written into an ABAC condition between single quotes; a quote or
  # backslash could change the condition's meaning. The prefix is empty (the
  # whole container) or ends in "/", as internal/model/location.go requires: the
  # condition matches blob names by string prefix, so "payments" would also
  # cover "payments-old/".
  validation {
    condition = alltrue([for l in var.config.state_locations :
      l.backend != "azurerm" || (
        can(regex("^[a-z0-9]{3,24}$", l.account)) &&
        can(regex("^[a-z0-9](?:[a-z0-9]|-[a-z0-9]){2,62}$", l.container)) &&
        !can(regex("['\\\\]", l.prefix)) && !startswith(l.prefix, "/") && !strcontains(l.prefix, "..") &&
        (l.prefix == "" || endswith(l.prefix, "/"))
      )
    ])
    error_message = "config.state_locations: an azurerm location needs a valid account and container, and its prefix is empty or ends in \"/\", with no leading \"/\", \"..\", quotes, or backslashes."
  }
  # A read scope is a subscription or a resource group, nothing else, whoever
  # calls this module (deploy/azure checks the same). main.tf decides between
  # built-in Reader and the role without the platform's data by comparing each
  # scope with the platform's subscription and resource group, and that
  # comparison is only complete for these two shapes: a management group or the
  # root scope contains the platform's resource group, and a resource inside it
  # (a Log Analytics workspace, say) is part of it, yet neither is equal to
  # either, so each would get built-in Reader over the platform's logs.
  validation {
    condition = alltrue([for s in var.config.read_scopes :
      can(regex("^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$", s)) ||
      can(regex("(?i)^/subscriptions/[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}(/resourceGroups/[^/]+)?$", s))
    ])
    error_message = "config.read_scopes: each is a subscription (its GUID, or /subscriptions/<GUID>) or a resource group (/subscriptions/<GUID>/resourceGroups/<name>). A management group, the root scope, or a single resource is refused: none of them can be compared with the platform's own resource group, whose logs a plan identity must not read."
  }
  validation {
    condition = alltrue(flatten([for i, a in var.config.state_locations : [
      for j, b in var.config.state_locations :
      i >= j || a.backend != b.backend || a.account != b.account || a.container != b.container || a.bucket != b.bucket ||
      !(startswith(a.prefix, b.prefix) || startswith(b.prefix, a.prefix))
    ]]))
    error_message = "config.state_locations: two locations of this workspace overlap (same container, and one prefix starts with the other)."
  }
}

variable "other_state_locations" {
  description = "State locations registered to every other workspace. The plan fails if one of this workspace's locations overlaps any of them: a plan identity may read one workspace's state only (Principle IV)."
  type = list(object({
    workspace = string
    account   = string
    container = string
    prefix    = string
  }))
  default = []
}

variable "assignments" {
  description = "Assignments for this workspace (model.Assignment), written to the registry."
  type = list(object({
    principal   = string
    caller_type = string
    operations  = list(string)
    quota = optional(object({
      runs_per_hour  = number
      max_concurrent = number
    }))
  }))
  default = []

  # Principals the Azure host's Plan API produces (internal/auth): entra:<object
  # id>, entra:agent:<agent identity client id>, and github:<owner id>/<repository
  # id> with canonical decimal IDs. deploy/azure validates its inputs with the same
  # patterns. Only these characters reach the record key, whose escaping in
  # records.tf covers ':' and '/'.
  validation {
    condition = alltrue([for a in var.assignments : can(regex(
      "^(entra:(agent:)?[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|github:[1-9][0-9]{0,19}/[1-9][0-9]{0,19})$", a.principal
    ))])
    error_message = "assignments: each principal must be entra:<object id>, entra:agent:<client id> (lowercase GUIDs), or github:<owner id>/<repository id>."
  }
  validation {
    condition     = length(distinct([for a in var.assignments : a.principal])) == length(var.assignments)
    error_message = "assignments: a principal may have only one assignment per workspace."
  }
  # The Plan API always treats GitHub and Entra agent tokens as cloud agents, so an
  # assignment that says otherwise would only mislead a reviewer.
  validation {
    condition = alltrue([for a in var.assignments :
      contains(["developer", "cloud_agent", "service"], a.caller_type) &&
      (!can(regex("^(github:|entra:agent:)", a.principal)) || a.caller_type == "cloud_agent")
    ])
    error_message = "assignments: caller_type is developer, cloud_agent, or service, and github: and entra:agent: principals are always cloud_agent."
  }
  # FR-027: generate is for developers only. A service caller must have a quota
  # (the Plan API refuses one without, internal/authz/quota.go).
  validation {
    condition = alltrue([for a in var.assignments :
      length(a.operations) > 0 &&
      length(setsubtract(a.operations, a.caller_type == "developer" ? ["plan", "drift", "generate"] : ["plan", "drift"])) == 0 &&
      (a.caller_type != "service" || (a.quota != null && try(a.quota.runs_per_hour > 0 && a.quota.max_concurrent > 0, false)))
    ])
    error_message = "assignments: operations are plan, drift, and (developers only) generate; a service caller needs a quota with positive runs_per_hour and max_concurrent."
  }
}

variable "platform" {
  description = "Outputs of modules/azure-platform."
  type = object({
    resource_group_name            = string
    location                       = string
    suffix                         = string
    environment_id                 = string
    storage_account_id             = string
    storage_account_name           = string
    platform_container_name        = string
    records_table_id               = string
    records_ready                  = string
    key_vault_id                   = string
    secret_ids                     = map(string)
    runner_blob_role_definition_id = string
    stores                         = map(string)
  })
}

variable "profile" {
  type = string
}

variable "subscription_id" {
  type = string
}

variable "runner_image" {
  description = "Runner image, by digest."
  type        = string
  validation {
    condition     = can(regex("@sha256:[0-9a-f]{64}$", var.runner_image))
    error_message = "The runner image must be referenced by digest (…@sha256:<64 hex>)."
  }
}

variable "catalog" {
  type = any
}

variable "plan_policy_blocking" {
  type    = bool
  default = false
}

variable "plan_policy_archive" {
  description = "modules/azure-platform's plan_policy_archive output: the adopter's policy archive's blob key and SHA-256, which the runner gets in its environment, and the read-only role it gets on that one blob. Null: the runner evaluates the policy in its image."
  type = object({
    key                       = string
    sha256                    = string
    reader_role_definition_id = string
  })
  default = null
  # The key is written into an ABAC condition between single quotes, and the
  # runner accepts only this form (internal/runner/policyarchive.go).
  validation {
    condition = var.plan_policy_archive == null || (
      can(regex("^policy/[a-z0-9][a-z0-9._-]{0,99}\\.tar\\.gz$", var.plan_policy_archive.key)) &&
      !strcontains(var.plan_policy_archive.key, "..") &&
      can(regex("^[0-9a-f]{64}$", var.plan_policy_archive.sha256))
    )
    error_message = "plan_policy_archive: key is policy/<name>.tar.gz (lowercase letters, digits, '.', '_', '-') and sha256 is 64 lowercase hexadecimal digits."
  }
}

variable "polling_interval_seconds" {
  description = "How often the job's scaler checks the queue. Lower starts runs sooner and costs more queue transactions."
  type        = number
  default     = 15
}

variable "max_concurrent_runs" {
  description = "Most executions of this workspace's runner job at once. The Plan API's per-workspace service-caller cap must stay below it (deploy/*: rate_limits)."
  type        = number
  default     = 10
  validation {
    condition     = var.max_concurrent_runs >= 1 && var.max_concurrent_runs <= 100 && floor(var.max_concurrent_runs) == var.max_concurrent_runs
    error_message = "max_concurrent_runs must be a whole number from 1 to 100."
  }
}

variable "tags" {
  type = map(string)
}

variable "image_registry" {
  description = "A private Azure Container Registry the runner image is pulled from with the workspace identity: its login server and resource ID. Null pulls anonymously (public image)."
  type = object({
    server = string
    id     = string
  })
  default = null
}

variable "gcp_state" {
  description = "The deployment's gcp_state: the GCP project that holds the workload identity pool and the plan service accounts for gcs state (deploy/crosscloud/azure-host-gcp-state). Null when the deployment plans no GCP state."
  type = object({
    project_id     = string
    project_number = string
  })
  default = null
  validation {
    condition = var.gcp_state == null || (
      can(regex("^[a-z][a-z0-9-]{4,28}[a-z0-9]$", var.gcp_state.project_id)) &&
      can(regex("^[1-9][0-9]{0,19}$", var.gcp_state.project_number))
    )
    error_message = "gcp_state: project_id is a GCP project ID and project_number its number."
  }
}

variable "warm_runner" {
  description = "Keep one warm runner of this workspace running (warm.tf; workspaces.<name>.warm_runner, FR-059): a Container App with one replica that takes runs from the workspace's queue, so a run starts without the job's container start. A fixed monthly cost (docs/cost.md). Off by default."
  type        = bool
  default     = false
  nullable    = false
}

variable "warm_poll_interval_seconds" {
  description = "How long the warm runner waits after finding the queue empty, in whole seconds from 1 to 10. Lower starts a run sooner and costs more queue transactions (about 0.9 million a month at 3 s)."
  type        = number
  default     = 3
  nullable    = false
  validation {
    condition     = var.warm_poll_interval_seconds >= 1 && var.warm_poll_interval_seconds <= 10 && floor(var.warm_poll_interval_seconds) == var.warm_poll_interval_seconds
    error_message = "warm_poll_interval_seconds must be a whole number from 1 to 10."
  }
}

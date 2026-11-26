variable "platform" {
  description = "The gcp-platform module's workspace_inputs output."
  type = object({
    project_id     = string
    region         = string
    name           = string
    profile        = string
    labels         = map(string)
    runner_image   = string
    catalog        = any
    bucket         = string
    database       = string
    network        = string
    subnetwork     = string
    runner_tag     = string
    api_member     = string
    secrets_parent = string
  })
}

variable "workspace" {
  description = "Workspace name: lowercase letters, digits, and hyphens, 3-40 characters."
  type        = string
  validation {
    condition     = can(regex("^[a-z0-9][a-z0-9-]{1,38}[a-z0-9]$", var.workspace))
    error_message = "Workspace names use lowercase letters, digits, and hyphens, 3-40 characters."
  }
}

variable "state_locations" {
  description = "State locations. gcs locations get read access here; azurerm locations are bound by the cross-cloud root."
  type = list(object({
    backend   = string
    bucket    = optional(string, "")
    prefix    = optional(string, "")
    account   = optional(string, "")
    container = optional(string, "")
  }))
  # The root validates overlaps across workspaces.
  validation {
    condition = alltrue([for l in var.state_locations : l.backend != "gcs" ||
    can(regex("^[a-z0-9][a-z0-9._-]{1,220}[a-z0-9]$", l.bucket))])
    error_message = "A gcs state location needs a bucket name: lowercase letters, digits, '.', '_' and '-', 3-222 characters."
  }
  # For every backend the prefix is empty (the whole bucket or container) or
  # ends in "/", as internal/model/location.go requires: a gcs prefix names a
  # managed folder, and an azurerm prefix is matched by string prefix, so
  # "payments" would also cover "payments-old/".
  validation {
    condition = alltrue([for l in var.state_locations :
    (l.prefix == "" || endswith(l.prefix, "/")) && !startswith(l.prefix, "/") && !strcontains(l.prefix, "..")])
    error_message = "A state location prefix is empty or ends in \"/\", with no leading \"/\" and no \"..\"."
  }
}

variable "read_scopes" {
  description = "Projects the plan identity may read for refresh. Each gets a custom plan-reader role."
  type        = list(string)
  default     = []
}

variable "base_read_permissions" {
  description = "Control-plane read permissions in every plan-reader role."
  type        = list(string)
}

variable "extra_read_actions" {
  description = "Extra permissions for this workspace's plan-reader role, chosen by an admin."
  type        = list(string)
  default     = []
}

variable "third_party_credentials" {
  description = "Environment variable name to Secret Manager secret ID. The secrets must exist (the root creates the containers)."
  type        = map(string)
  default     = {}
}

variable "run_timeout_minutes" {
  description = "Run time limit."
  type        = number
  default     = 30
  validation {
    condition     = var.run_timeout_minutes >= 1 && floor(var.run_timeout_minutes) == var.run_timeout_minutes
    error_message = "run_timeout_minutes must be a whole number of minutes, at least 1."
  }
}

variable "warm_runner" {
  description = "Keep one instance of this workspace's runner waiting in a Cloud Run worker pool, offered each run through a Pub/Sub topic (warm.tf). A fixed charge for as long as it is on (docs/cost.md); the job stays the fallback."
  type        = bool
  default     = false
}

variable "warm_runner_size" {
  description = "The warm instance's CPU and memory limits. The default, 1 vCPU and 1 GiB, is the smallest size with room to spare for the plans measured on real deployments (about 0.7 vCPU and 0.32 GiB at their peak); the job keeps 2 vCPU and 4 GiB, which cost nothing while idle. A plan that needs more memory than this fails on the warm instance."
  type = object({
    cpu    = optional(string, "1")
    memory = optional(string, "1Gi")
  })
  default = {}

  validation {
    condition     = contains(["1", "2", "4"], var.warm_runner_size.cpu)
    error_message = "warm_runner_size.cpu must be \"1\", \"2\" or \"4\"."
  }
  validation {
    condition     = can(regex("^[1-9][0-9]*(Mi|Gi)$", var.warm_runner_size.memory))
    error_message = "warm_runner_size.memory must be a whole number of Mi or Gi, for example \"1Gi\" or \"512Mi\"."
  }
  validation {
    # Cloud Run's limits: at least 512 MiB, at most 4 GiB per vCPU, and at
    # least 2 GiB with 4 vCPUs.
    condition = !can(regex("^[1-9][0-9]*(Mi|Gi)$", var.warm_runner_size.memory)) || !contains(["1", "2", "4"], var.warm_runner_size.cpu) || (
      (endswith(var.warm_runner_size.memory, "Gi") ? 1024 : 1) * tonumber(trimsuffix(trimsuffix(var.warm_runner_size.memory, "Gi"), "Mi")) >= (var.warm_runner_size.cpu == "4" ? 2048 : 512) &&
      (endswith(var.warm_runner_size.memory, "Gi") ? 1024 : 1) * tonumber(trimsuffix(trimsuffix(var.warm_runner_size.memory, "Gi"), "Mi")) <= 4096 * tonumber(var.warm_runner_size.cpu)
    )
    error_message = "warm_runner_size.memory must be at least 512Mi (2Gi with 4 vCPUs) and at most 4Gi per vCPU."
  }
}

variable "plan_policy_blocking" {
  description = "Whether a plan policy failure blocks the run (SPECPLAN_PLAN_POLICY_BLOCKING)."
  type        = bool
  default     = false
}

variable "plan_policy_archive" {
  description = "modules/gcp-platform's plan_policy_archive output: the adopter's policy archive's object name in the platform bucket and its SHA-256, which the runner gets in its environment; the runner may read that one object. Null: the runner evaluates the policy in its image."
  type = object({
    key    = string
    sha256 = string
  })
  default = null
  # The name is written into an IAM condition between double quotes, and the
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

variable "iam_propagation_seconds" {
  description = "How long the apply waits after this workspace's grants (the API's right to run the job, the runner's reads), so a run started right after a fresh apply finds them in effect."
  type        = number
  default     = 120
  validation {
    condition     = var.iam_propagation_seconds >= 0 && floor(var.iam_propagation_seconds) == var.iam_propagation_seconds
    error_message = "iam_propagation_seconds is a whole number of seconds, 0 or more."
  }
}

variable "assignments" {
  description = "Assignments for this workspace, as model.Assignment."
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
  # The Plan API lowercases principals and looks assignments up by
  # authz.PrincipalKey. main.tf escapes ':', '/', and '+'; every other character
  # allowed here is one PrincipalKey keeps, so the key written always matches.
  # entra:agent:<client id> is an Entra agent identity (internal/auth/entra.go).
  # deploy/gcp validates its inputs with the same pattern.
  validation {
    condition     = alltrue([for a in var.assignments : can(regex("^(entra:(agent:)?|google:|github:)[a-z0-9.@_/+-]+$", a.principal))])
    error_message = "Each principal must be <entra|entra:agent|google|github>:<value>, where the value uses only lowercase letters, digits, and . @ _ / + - (the Plan API lowercases principals, so write emails and IDs in lowercase)."
  }
  validation {
    condition     = length(distinct([for a in var.assignments : a.principal])) == length(var.assignments)
    error_message = "A principal may have only one assignment per workspace."
  }
}

variable "azure_state" {
  description = "The deployment's azure_state, with this workspace's Azure plan identity (client_id, from deploy/crosscloud/gcp-host-azure-state) once it exists. Null when the deployment plans no Azure state."
  type = object({
    tenant_id       = string
    subscription_id = string
    client_id       = optional(string)
  })
  default = null
  validation {
    condition = var.azure_state == null || (
      can(regex("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$", var.azure_state.tenant_id)) &&
      can(regex("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$", var.azure_state.subscription_id)) &&
      (try(var.azure_state.client_id, null) == null || can(regex("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$", var.azure_state.client_id)))
    )
    error_message = "azure_state: tenant_id, subscription_id, and client_id are lowercase GUIDs."
  }
}

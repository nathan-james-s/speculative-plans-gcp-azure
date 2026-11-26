variable "project_id" {
  description = "Project that hosts the platform."
  type        = string
}

variable "region" {
  description = "Region for Cloud Run, Firestore, the bucket, and the subnet."
  type        = string
}

variable "name" {
  description = "Prefix for resource names."
  type        = string
}

variable "profile" {
  description = "minimal or hardened. This module builds the minimal profile; hardened adds modules/gcp-hardened, which sets hardened."
  type        = string
}

variable "hardened" {
  description = <<-EOT
    Null on the minimal profile. On the hardened profile, from modules/gcp-hardened:
    api_network_interface, the Plan API's Direct VPC egress (all traffic); and
    storage_ip_filter, or null, which limits the platform bucket to the runner
    subnet, vpc_ranges, and public_cidrs (bucket IP filtering).
  EOT
  type = object({
    api_network_interface = object({
      network    = string
      subnetwork = string
      tags       = list(string)
    })
    storage_ip_filter = optional(object({
      vpc_ranges   = list(string)
      public_cidrs = list(string)
    }))
  })
  default = null
}

variable "labels" {
  description = "Labels added to every resource that takes labels."
  type        = map(string)
}

variable "images" {
  description = "Image references by digest: { planapi, runner }."
  type = object({
    planapi = string
    runner  = string
  })
}

variable "admins" {
  description = "Principals who can see all runs."
  type        = list(string)
}

variable "issuers" {
  description = "Trusted OIDC issuers, as model.TrustedIssuer."
  type = list(object({
    issuer    = string
    audiences = list(string)
    kind      = string
  }))
}

variable "agent_client_ids" {
  description = "Client IDs whose developer tokens are recorded as local_agent."
  type        = list(string)
  default     = []
}

variable "catalog" {
  description = "Approved catalog, as model.ApprovedCatalog. Passed whole to the API (SPECPLAN_CATALOG) and, through workspace_inputs, to every runner."
  type = object({
    providers             = list(string)
    module_sources        = list(string)
    data_http_hosts       = list(string)
    env_allowlist         = list(string)
    egress_destinations   = list(string)
    data_source_allowlist = optional(list(string), [])
  })
}

variable "protect_audit_data" {
  description = "Keep the records, the platform bucket's objects, and the audit log bucket from destroy: Firestore delete protection on, no force_destroy on the platform bucket, deletion_policy PREVENT on the audit log bucket. deploy/gcp sets it on the hardened profile only; turn it off and apply before a destroy."
  type        = bool
  default     = false
}

variable "rate_limits" {
  description = "Per-caller defaults, and the per-workspace cap on unfinished service-caller runs."
  type = object({
    requests_per_minute                  = number
    max_concurrent_runs                  = number
    service_max_concurrent_per_workspace = number
  })
}

variable "image_mirror" {
  description = "Pull both images through Artifact Registry remote repositories in this project (one per upstream registry) instead of from the public registry."
  type        = bool
  default     = false
}

variable "retention" {
  description = "Days to keep run output (the bucket's lifecycle rule, and the API's pruning of run records) and audit (the API's pruning of audit records, and the audit log bucket)."
  type = object({
    output_days = number
    audit_days  = number
  })
  validation {
    condition     = var.retention.output_days >= 1 && var.retention.audit_days >= 1 && var.retention.audit_days <= 3650
    error_message = "retention: output_days at least 1; audit_days from 1 to 3650 (a log bucket's range)."
  }
}

variable "sweep_interval_minutes" {
  description = "How often Cloud Scheduler calls the Plan API's sweep (sweep.tf): a divisor of 60 below 60."
  type        = number
  default     = 15
  validation {
    condition     = contains([1, 2, 3, 4, 5, 6, 10, 12, 15, 20, 30], var.sweep_interval_minutes)
    error_message = "sweep_interval_minutes must be 1, 2, 3, 4, 5, 6, 10, 12, 15, 20, or 30."
  }
}

variable "exclude_api_request_logs" {
  description = "Exclude Cloud Run's request logs of the Plan API (status below 500) from _Default. The API logs every request itself."
  type        = bool
  default     = true
}

variable "allow_gcloud_sign_in" {
  description = "Passed to the API as SPECPLAN_GCP_ALLOW_GCLOUD_SIGNIN. The root also leaves gcloud's client out of the trusted audiences when false."
  type        = bool
  default     = true
}

variable "api_max_instances" {
  description = "Upper bound on API instances."
  type        = number
}

variable "deprivilege_default_service_accounts" {
  description = "Remove the automatic Editor grant from the project's default compute service account (docs/spikes/gcp-job-exec.md). Not restored on destroy."
  type        = bool
  default     = true
}

variable "firestore_database" {
  description = "Firestore database ID for the platform's records (4-63 characters). Empty means \"<name>-records\"."
  type        = string
  default     = ""
}

variable "iam_propagation_seconds" {
  description = "How long to wait after the API's grants before starting the API. IAM grants take a minute or two to apply everywhere; without the wait the API answers 500 (Firestore PermissionDenied) right after a fresh apply."
  type        = number
  default     = 120
  validation {
    condition     = var.iam_propagation_seconds >= 0 && floor(var.iam_propagation_seconds) == var.iam_propagation_seconds
    error_message = "iam_propagation_seconds is a whole number of seconds, 0 or more."
  }
}

variable "warm_workspaces" {
  description = "Workspaces whose warm runner is on (modules/gcp-workspace, warm_runner). When any is, the Pub/Sub API is enabled and the API is told where to offer their runs."
  type        = list(string)
  default     = []
  validation {
    condition     = alltrue([for w in var.warm_workspaces : can(regex("^[a-z0-9][a-z0-9-]{1,38}[a-z0-9]$", w))]) && length(distinct(var.warm_workspaces)) == length(var.warm_workspaces)
    error_message = "warm_workspaces: distinct workspace names (lowercase letters, digits, and hyphens, 3-40 characters)."
  }
}

variable "plan_policy_archive" {
  description = "The adopter's plan policy archive to upload (policy.tf): a local gzip-compressed tar of Rego files and its SHA-256 (64 lowercase hex digits), which must match the file. Null (the default) uploads nothing; the runners evaluate the policy in their image."
  type = object({
    path   = string
    sha256 = string
  })
  default = null
  validation {
    condition     = var.plan_policy_archive == null || can(regex("^[0-9a-f]{64}$", var.plan_policy_archive.sha256))
    error_message = "plan_policy_archive.sha256 is the archive's SHA-256 as 64 lowercase hexadecimal digits."
  }
  validation {
    condition     = var.plan_policy_archive == null || try(filesha256(var.plan_policy_archive.path) == var.plan_policy_archive.sha256, false)
    error_message = "plan_policy_archive: the file at path must exist and its SHA-256 must be sha256."
  }
}

variable "subnet_cidr" {
  description = "Range of the runner subnet used by Direct VPC egress. Cloud Run recommends /26 or larger."
  type        = string
  default     = "10.8.0.0/24"
}

variable "name" {
  description = "Prefix for resource names."
  type        = string
}

variable "location" {
  description = "Azure region."
  type        = string
}

variable "profile" {
  description = "minimal or hardened. The hardened profile's network comes from modules/azure-hardened, through network."
  type        = string
  default     = "minimal"
  validation {
    condition     = contains(["minimal", "hardened"], var.profile)
    error_message = "profile must be minimal or hardened."
  }
}

variable "network" {
  description = <<-EOT
    Hardened profile only, null on minimal. subnet_id: the Container Apps
    environment's subnet (modules/azure-hardened). operator_cidrs: public address
    ranges, besides that subnet, that may reach the platform storage account
    (Terraform writes the registry records there; operators inspect it). Key
    Vault accepts the subnet only: Terraform and operators set secrets through
    Azure Resource Manager.
  EOT
  type = object({
    subnet_id      = string
    operator_cidrs = list(string)
  })
  default = null
}

variable "tenant_id" {
  type = string
}

variable "subscription_id" {
  type = string
}

variable "tags" {
  description = "Tags for every resource, already including app and managed-by."
  type        = map(string)
}

variable "planapi_image" {
  description = "Plan API image, by digest."
  type        = string
  validation {
    condition     = can(regex("@sha256:[0-9a-f]{64}$", var.planapi_image))
    error_message = "The Plan API image must be referenced by digest (…@sha256:<64 hex>)."
  }
}

variable "runner_image" {
  description = "Runner image, by digest. Only read here to set up the image mirror; the platform module's images output gives the reference workspaces pull."
  type        = string
  validation {
    condition     = can(regex("@sha256:[0-9a-f]{64}$", var.runner_image))
    error_message = "The runner image must be referenced by digest (…@sha256:<64 hex>)."
  }
}

variable "image_mirror" {
  description = "Create a container registry (ACR Basic) whose artifact cache pulls both images from their public registry, and pull them through it. Alternative to image_registry."
  type        = bool
  default     = false
}

variable "admins" {
  description = "Principals (entra:<object id>) who can see all runs."
  type        = list(string)
  default     = []
}

variable "api_callers" {
  description = "Entra object IDs that may sign in to the API (developers, admins, service callers). The API's service principal requires assignment, so nobody else can get a token for it."
  type        = list(string)
  default     = []
}

variable "github_issuer_enabled" {
  description = "Trust GitHub's OIDC issuer (set when trusted_github_repositories is not empty)."
  type        = bool
  default     = false
}

variable "rate_limits" {
  description = "Per-caller requests per minute and concurrent runs, and the per-workspace cap on unfinished service-caller runs."
  type = object({
    requests_per_minute                  = number
    max_concurrent_runs                  = number
    service_max_concurrent_per_workspace = number
  })
}

variable "catalog" {
  description = "model.ApprovedCatalog, passed to the API and runners as JSON."
  type        = any
}

variable "retention" {
  description = "Days to keep run output (blob lifecycle, and the API's pruning of run records) and audit (the API's pruning of audit records, and the audit log workspace's retention, 30-730 days)."
  type = object({
    output_days = number
    audit_days  = number
  })
  validation {
    condition     = var.retention.output_days >= 1 && var.retention.audit_days >= 30 && var.retention.audit_days <= 730
    error_message = "retention: output_days at least 1; audit_days from 30 to 730 (Log Analytics retention)."
  }
}

variable "log_daily_cap_gb" {
  description = "Daily ingestion cap of the platform log workspace: everything the Container Apps environment logs, and storage and Key Vault access logs."
  type        = number
}

variable "sweep_interval_minutes" {
  description = "How often the Logic App calls the Plan API's sweep (sweep.tf)."
  type        = number
  default     = 15
  validation {
    condition     = var.sweep_interval_minutes >= 1 && var.sweep_interval_minutes <= 60 && floor(var.sweep_interval_minutes) == var.sweep_interval_minutes
    error_message = "sweep_interval_minutes is a whole number from 1 to 60."
  }
}

variable "audit_log_daily_cap_gb" {
  description = "Daily ingestion cap of the audit log workspace, which keeps only the Plan API's audit lines (monitoring.tf)."
  type        = number
  default     = 1
}

variable "api_max_instances" {
  type = number
}

variable "trusted_proxy_hops" {
  description = <<-EOT
    Proxies in front of the Plan API that append the address they received a
    request from to X-Forwarded-For (SPECPLAN_TRUSTED_PROXY_HOPS). 1 on both
    profiles: the only one is the Container Apps ingress (Envoy), which appends
    the client's address as the rightmost entry. On the hardened profile the
    environment's public ingress also passes Azure's Standard Load Balancer in
    the managed resource group, which forwards packets at layer 4 and never
    reads or writes HTTP headers, so it adds no entry. Raise it by one for each
    proxy you put in front that appends (Front Door, Application Gateway).
  EOT
  type        = number
  default     = 1
  validation {
    condition     = var.trusted_proxy_hops >= 0 && var.trusted_proxy_hops <= 5 && floor(var.trusted_proxy_hops) == var.trusted_proxy_hops
    error_message = "trusted_proxy_hops is a whole number from 0 to 5 (internal/config, MaxTrustedProxyHops)."
  }
}

variable "api_allowed_cidrs" {
  description = "Client ranges allowed to reach the API. Empty allows everyone (the API authenticates every request). When set, the sweep Logic App's outbound addresses are added (api.tf)."
  type        = list(string)
  default     = []
}

variable "key_vault_purge_protection" {
  type = bool
}

variable "enable_device_code_login" {
  type = bool
}

variable "secret_names" {
  description = "Every third-party credential secret name used by any workspace. The module creates each secret with a placeholder value that an admin replaces; Terraform never sets or reads the real value."
  type        = set(string)
  default     = []
}

variable "budget" {
  type = object({
    monthly_amount = number
    alert_emails   = list(string)
  })
  default = null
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

variable "image_registry" {
  description = "A private Azure Container Registry the images are pulled from with managed identities: its login server and resource ID. Null pulls anonymously (public images)."
  type = object({
    server = string
    id     = string
  })
  default = null
}

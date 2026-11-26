# Inputs follow specs/001-speculative-plan-platform/contracts/deploy-variables.md.

# ---------------------------------------------------------------- GCP host

variable "project_id" {
  description = "The project to deploy into. The deployer needs roles/owner on it, and nothing above it."
  type        = string
  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{4,28}[a-z0-9]$", var.project_id))
    error_message = "project_id must be a GCP project ID."
  }
}

variable "region" {
  description = "Region for every regional resource, for example us-central1."
  type        = string
  validation {
    condition     = can(regex("^[a-z]+-[a-z]+[0-9]$", var.region))
    error_message = "region must be a GCP region such as us-central1."
  }
}

variable "oauth_client_id" {
  description = "Optional. A Desktop OAuth client ID created once in the console; when set, developer tokens must be issued to this client (research.md R14). Empty means gcloud identity tokens."
  type        = string
  default     = ""
  validation {
    condition     = var.oauth_client_id == "" || can(regex("^[0-9]+-[a-z0-9]+\\.apps\\.googleusercontent\\.com$", var.oauth_client_id))
    error_message = "oauth_client_id must look like <number>-<id>.apps.googleusercontent.com."
  }
}

variable "allow_gcloud_sign_in" {
  description = "Accept developers' gcloud identity tokens (`gcloud auth print-identity-token`), whose audience is gcloud's own OAuth client, shared by every gcloud user, so a token is replayable between services that accept them. Set false, with oauth_client_id, to accept developer tokens issued to your own client only. Service callers' tokens (audience: the API URL) are accepted either way."
  type        = bool
  default     = true
}

variable "oauth_client_secret" {
  description = "Optional. The \"client secret\" Google issues with the Desktop OAuth client in oauth_client_id. Google requires it on the token request even with PKCE, but does not treat it as confidential for desktop clients (see the README). Passed to developers in the login_config output, which is therefore sensitive."
  type        = string
  default     = ""
  sensitive   = true
  validation {
    condition     = var.oauth_client_secret == "" || can(regex("^[A-Za-z0-9_-]{8,128}$", var.oauth_client_secret))
    error_message = "oauth_client_secret must be the client secret shown for the Desktop OAuth client (letters, digits, - and _)."
  }
}

variable "azure_state" {
  description = "Optional { tenant_id, subscription_id, client_ids }, hardened profile only (minimal runners can't reach Entra or Blob Storage). Enables workspaces with azurerm state; the bindings come from deploy/crosscloud/gcp-host-azure-state, whose azure_state output (with client_ids, one Azure plan identity per workspace with azurerm state) is what to set here after it is applied."
  type = object({
    tenant_id       = string
    subscription_id = string
    client_ids      = optional(map(string), {})
  })
  default = null
}

# ---------------------------------------------------------------- common

variable "name" {
  description = "Prefix for resource names: a lowercase letter, then letters, digits, and single hyphens; 3-16 characters, the same rule as deploy/azure."
  type        = string
  default     = "specplan"
  # 16 is the longest that keeps every derived name valid: the longest is the
  # conformance caller's service account, <name>-cf-unassigned, at the 30
  # characters a service account ID allows.
  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{1,14}[a-z0-9]$", var.name)) && !strcontains(var.name, "--")
    error_message = "name: 3-16 lowercase letters, digits, and single hyphens, starting with a letter."
  }
}

variable "profile" {
  description = "minimal (the default) or hardened: an egress proxy that allows runners only the names in catalog.egress_destinations, audit data protected from destroy, and, as an opt-in, the platform bucket limited to the platform's network (see hardened and docs/deploy-gcp.md)."
  type        = string
  default     = "minimal"
  validation {
    condition     = contains(["minimal", "hardened"], var.profile)
    error_message = "profile must be \"minimal\" or \"hardened\"."
  }
}

variable "hardened" {
  description = <<-EOT
    Settings of the hardened profile; leave unset on minimal.
    restrict_platform_storage (false): an opt-in that has not run on a real
    deployment. Limits the platform bucket to the platform's network and
    storage_allowed_cidrs with bucket IP filtering. The deployer then needs
    roles/storage.admin besides roles/owner (Owner lacks
    storage.buckets.setIpFilter and getIpFilter), and storage_allowed_cidrs must
    list the public ranges Terraform and admins reach Cloud Storage from.
    protect_audit_data (true): destroy can't remove the record store (Firestore
    delete protection), the platform bucket while it holds objects (no
    force_destroy), or the audit log bucket (deletion_policy PREVENT). Set false
    and apply before a destroy.
    proxy_machine_type (e2-micro) and proxy_zone ("<region>-a"): the egress proxy VM.
  EOT
  type = object({
    restrict_platform_storage = optional(bool, false)
    storage_allowed_cidrs     = optional(list(string), [])
    protect_audit_data        = optional(bool, true)
    proxy_machine_type        = optional(string, "e2-micro")
    proxy_zone                = optional(string, "")
  })
  default  = {}
  nullable = false
}

variable "images" {
  description = <<-EOT
    Image references, by digest: { planapi, runner }. The defaults are public
    Google sample images used as placeholders until the platform's signed
    releases exist; they prove the infrastructure deploys but do not plan
    anything. Override them with release or build-from-source digests.
  EOT
  type = object({
    planapi = string
    runner  = string
  })
  default = {
    planapi = "us-docker.pkg.dev/cloudrun/container/hello@sha256:04e460afdf4c4c8e615b809d3b41249f89af11ef5358a81fc62b3f09a70c6169"
    runner  = "us-docker.pkg.dev/cloudrun/container/job@sha256:af056db16473e4edf98189558ea9810e564bfc73c67b944c632a6d04db3cc8c2"
  }
  validation {
    condition = alltrue([for i in [var.images.planapi, var.images.runner] :
    can(regex("^[a-z0-9.-]+(:[0-9]+)?/[a-z0-9._/-]+@sha256:[a-f0-9]{64}$", i))])
    error_message = "images must be referenced by digest: <registry>/<path>@sha256:<64 hex> (FR-054)."
  }
}

variable "admins" {
  description = "Principals who can see all runs, as \"google:<email>\" in lowercase."
  type        = list(string)
  default     = []
  # Google identities only: GitHub repositories are always cloud agents, and
  # this host trusts no Entra issuer, so an entra: principal could never sign in
  # (validation.tf, principal_re).
  validation {
    condition     = alltrue([for p in var.admins : can(regex("^google:[a-z0-9.@_/+-]+$", p))])
    error_message = "admins must be google:<email> in lowercase. The GCP host trusts no Entra issuer, so entra: principals can never sign in, and GitHub repositories are always cloud agents."
  }
}

variable "workspaces" {
  description = "Workspaces; see contracts/deploy-variables.md."
  type = map(object({
    state_locations = list(object({
      backend   = string
      bucket    = optional(string, "")
      prefix    = optional(string, "")
      account   = optional(string, "")
      container = optional(string, "")
      # Not available on this host: declared only so that setting it is refused
      # with a clear error (validation.tf) rather than silently dropped. All of
      # a deployment's azurerm state is in azure_state.subscription_id.
      subscription_id = optional(string, "")
    }))
    read_scopes             = optional(list(string), [])
    developers              = optional(list(string), [])
    third_party_credentials = optional(map(string), {})
    extra_read_actions      = optional(list(string), [])
    # Not available, and not part of the workspace record: declared only so
    # that setting it is refused with a clear error (validation.tf) rather than
    # silently dropped. Module sources are approved in catalog.module_sources.
    module_source_allowlist = optional(list(string), [])
    run_timeout_minutes     = optional(number, 30)
    # Keep one runner of this workspace waiting (a Cloud Run worker pool) so a
    # run starts in seconds; a fixed monthly charge per workspace (docs/cost.md).
    warm_runner = optional(bool, false)
    # The warm instance's size. The default is the smallest that ran every
    # plan of the live runs with room to spare (docs/decisions.md); the job
    # keeps its own, larger size. Raise it for a workspace whose plans need
    # more memory: a plan that outgrows the warm instance fails.
    warm_runner_size = optional(object({
      cpu    = optional(string, "1")
      memory = optional(string, "1Gi")
    }), {})
  }))
  default = {}
}

variable "trusted_github_repositories" {
  description = "Cloud agents: GitHub repositories trusted by numeric owner and repository ID."
  type = list(object({
    owner_id      = string
    repository_id = string
    workspace     = string
    operations    = list(string)
  }))
  default = []
}

variable "service_callers" {
  description = "Service callers and their quotas."
  type = list(object({
    principal      = string
    workspace      = string
    operations     = list(string)
    runs_per_hour  = number
    max_concurrent = number
  }))
  default = []
}

variable "rate_limits" {
  description = <<-EOT
    requests_per_minute and max_concurrent_runs: per caller, across workspaces.
    workspace_max_concurrent_runs: most runs one workspace runs at once (on GCP
    the host has no per-job cap; see the README). service_max_concurrent_per_workspace:
    unfinished service-caller runs one workspace allows at once, across all its
    service callers; it must stay below workspace_max_concurrent_runs so
    interactive runs always have room.
  EOT
  type = object({
    requests_per_minute                  = optional(number, 120)
    max_concurrent_runs                  = optional(number, 10)
    workspace_max_concurrent_runs        = optional(number, 10)
    service_max_concurrent_per_workspace = optional(number, 3)
  })
  default = {}
  validation {
    condition     = alltrue([for v in values(var.rate_limits) : v >= 1 && floor(v) == v]) && var.rate_limits.workspace_max_concurrent_runs <= 100
    error_message = "rate_limits: every limit is a whole number of at least 1, and workspace_max_concurrent_runs is at most 100."
  }
  validation {
    condition     = var.rate_limits.service_max_concurrent_per_workspace < var.rate_limits.workspace_max_concurrent_runs
    error_message = "rate_limits: service_max_concurrent_per_workspace must be below workspace_max_concurrent_runs, or scheduled runs could fill a workspace and starve interactive plans."
  }
}

variable "catalog" {
  description = "Approved catalog: providers (defaults to the runner image's mirror, images/runner/providers.hcl; a provider that is not listed is denied by the source check), module_sources, data_http_hosts, env_allowlist, egress_destinations (hardened profile only: exact host names runners may reach on TCP 443, besides Google APIs), data_source_allowlist (data source types the source check refuses because they return stored content or secrets, allowed here for every caller of every workspace; terraform_remote_state and external can't be allowed)."
  type = object({
    providers             = optional(list(string), ["hashicorp/azurerm", "hashicorp/azuread", "hashicorp/google", "hashicorp/random", "hashicorp/null", "hashicorp/time", "hashicorp/http"])
    module_sources        = optional(list(string), [])
    data_http_hosts       = optional(list(string), [])
    env_allowlist         = optional(list(string), [])
    egress_destinations   = optional(list(string), [])
    data_source_allowlist = optional(list(string), [])
  })
  default = {}
}

variable "retention" {
  description = "Days to keep run output (bundles, inputs, and output in storage, and run records) and audit (audit records, and the audit log bucket)."
  type = object({
    output_days = optional(number, 30)
    audit_days  = optional(number, 365)
  })
  default = {}
  # The same range as deploy/azure, where 30-730 is what a Log Analytics
  # workspace can keep.
  validation {
    condition = (var.retention.output_days >= 1 && floor(var.retention.output_days) == var.retention.output_days &&
      var.retention.audit_days >= 30 && var.retention.audit_days <= 730 && floor(var.retention.audit_days) == var.retention.audit_days &&
    var.retention.audit_days >= var.retention.output_days)
    error_message = "retention: output_days is a whole number of at least 1; audit_days a whole number from 30 to 730, and at least output_days."
  }
}

variable "deploy_sample_estate" {
  description = "Deploy the sample estate (modules/sample-estate-gcp): a state bucket, its stand-in apply identity, the conformance suite's test callers, and the workspaces payments-dev and network-prod, with the admins as developers. Apply the units in examples/sample-estate/gcp to it; see the sample_estate output. Off by default: it creates an apply identity that can write sample state, and a default deploy creates nothing that can write state (Principle I). Turn it on to try the platform or run the conformance suite."
  type        = bool
  default     = false
}

variable "sample_estate_warm_runner" {
  description = "With deploy_sample_estate: turn the warm runner on for the sample's primary workspace, payments-dev (workspaces.<name>.warm_runner), as the conformance suite's warm runner tests need. A fixed charge while it is on (docs/cost.md). Refused without deploy_sample_estate."
  type        = bool
  default     = false
}

variable "plan_policy_bundle" {
  description = "The plan policy and whether a failure blocks the run: { source, archive, blocking }. source = \"starter\" (the default) is the policy in the runner image; source = \"archive\" uploads your policy archive (archive.path, a local gzip-compressed tar of .rego files, with its SHA-256 in archive.sha256) to platform storage, and every runner evaluates it instead."
  type = object({
    source = optional(string, "starter")
    archive = optional(object({
      path   = optional(string)
      sha256 = optional(string)
    }))
    blocking = optional(bool, false)
  })
  default  = {}
  nullable = false
  validation {
    condition     = contains(["starter", "archive"], var.plan_policy_bundle.source)
    error_message = "plan_policy_bundle.source is \"starter\" (the policy in the runner image) or \"archive\" (your policy archive, uploaded to platform storage)."
  }
  validation {
    condition     = var.plan_policy_bundle.source != "starter" || var.plan_policy_bundle.archive == null
    error_message = "plan_policy_bundle.archive is used only with source = \"archive\": set the source or remove the archive."
  }
  validation {
    condition     = var.plan_policy_bundle.source != "archive" || try(length(var.plan_policy_bundle.archive.path) > 0, false)
    error_message = "plan_policy_bundle.source = \"archive\" needs archive.path: the local path of your policy archive, a gzip-compressed tar of .rego files (COPYFILE_DISABLE=1 tar -czf plan-policy.tar.gz -C <policy dir> .; on macOS the variable keeps tar from adding ._ files, which runners refuse)."
  }
  validation {
    condition     = var.plan_policy_bundle.source != "archive" || can(regex("^[0-9a-f]{64}$", var.plan_policy_bundle.archive.sha256))
    error_message = "plan_policy_bundle.source = \"archive\" needs archive.sha256: the archive's SHA-256 as 64 lowercase hexadecimal digits (sha256sum plan-policy.tar.gz). The runners refuse an archive that doesn't match it."
  }
  validation {
    condition = (var.plan_policy_bundle.source != "archive" ||
      !can(regex("^[0-9a-f]{64}$", var.plan_policy_bundle.archive.sha256)) || !try(length(var.plan_policy_bundle.archive.path) > 0, false) ||
    try(filesha256(var.plan_policy_bundle.archive.path) == var.plan_policy_bundle.archive.sha256, false))
    error_message = "plan_policy_bundle.archive: the file at archive.path must exist and its SHA-256 must be archive.sha256."
  }
}

variable "tags" {
  description = "Labels added to every resource. app and managed-by are set by the root."
  type        = map(string)
  default     = {}
  validation {
    condition = alltrue([for k, v in var.tags :
    can(regex("^[a-z][a-z0-9_-]{0,62}$", k)) && can(regex("^[a-z0-9_-]{0,63}$", v))])
    error_message = "GCP labels: keys start with a lowercase letter; keys and values use lowercase letters, digits, _ and -, up to 63 characters."
  }
}

variable "budget" {
  description = "Same shape as the Azure root, but not available on GCP: a budget needs billing-account rights, which this root never asks for. Must stay null; the README shows how to create one in Billing."
  type = object({
    monthly_amount = number
    alert_emails   = list(string)
  })
  default = null
}

variable "log_daily_cap_gb" {
  description = "Same shape as the Azure root, but not available on GCP: Cloud Logging has no ingestion cap a project can set. Must stay 1 (the default). What the project can do instead is exclude_api_request_logs; see the README."
  type        = number
  default     = 1
}

variable "exclude_api_request_logs" {
  description = "Keep Cloud Run's request logs of the Plan API (status below 500) out of _Default: anyone on the internet can make the API log a request, and the API writes its own request and audit line for each. Never excludes audit lines, which also go to their own bucket."
  type        = bool
  default     = true
}

variable "api_max_instances" {
  description = "Upper bound on API instances; bounds cost under load."
  type        = number
  default     = 5
  # The same range as deploy/azure. Each instance counts the per-caller request
  # limit on its own, so this also bounds the effective limit.
  validation {
    condition     = var.api_max_instances >= 1 && var.api_max_instances <= 30 && floor(var.api_max_instances) == var.api_max_instances
    error_message = "api_max_instances must be a whole number from 1 to 30."
  }
}

variable "image_mirror" {
  description = "Pull both images through Artifact Registry remote repositories in this project (no fixed cost; storage above 0.5 GB is 0.10 USD per GB a month). Images must come from an external registry such as ghcr.io; see the README."
  type        = bool
  default     = false
}

variable "deprivilege_default_service_accounts" {
  description = "Remove the automatic roles/editor grant from the project's default compute service account. Not restored on destroy."
  type        = bool
  default     = true
}

variable "preflight_owner_via_group" {
  description = "Set when the deployer holds roles/owner through a group, which the preflight can't see."
  type        = bool
  default     = false
}

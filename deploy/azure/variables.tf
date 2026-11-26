# Inputs from specs/001-speculative-plan-platform/contracts/deploy-variables.md.

variable "subscription_id" {
  description = "The subscription to deploy into."
  type        = string
  validation {
    condition     = can(regex("^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$", var.subscription_id))
    error_message = "subscription_id must be a subscription GUID (8-4-4-4-12 hexadecimal digits)."
  }
}

variable "tenant_id" {
  description = "The Entra tenant of the subscription."
  type        = string
  validation {
    condition     = can(regex("^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$", var.tenant_id))
    error_message = "tenant_id must be a tenant GUID (8-4-4-4-12 hexadecimal digits)."
  }
}

variable "name" {
  description = "Prefix for resource names."
  type        = string
  default     = "specplan"
  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{1,14}[a-z0-9]$", var.name)) && !strcontains(var.name, "--")
    error_message = "name: 3-16 lowercase letters, digits, and single hyphens, starting with a letter."
  }
}

variable "location" {
  description = "Azure region, for example eastus."
  type        = string
}

variable "profile" {
  description = "minimal (default) or hardened."
  type        = string
  default     = "minimal"
  validation {
    condition     = contains(["minimal", "hardened"], var.profile)
    error_message = "profile must be minimal or hardened."
  }
}

variable "hardened" {
  description = <<-EOT
    Settings of the hardened profile (profile = "hardened"); refused on minimal.
    operator_cidrs (required): the public address ranges Terraform and operators
    reach the platform storage account from; its firewall refuses every other
    network but the environment's subnet. Terraform writes the registry records
    there, so the machine that applies must be in one of them. address_space: the
    virtual network's range, /22 or larger. proxy_vm_size: the egress proxy VM.
  EOT
  type = object({
    operator_cidrs = list(string)
    address_space  = optional(string, "10.90.0.0/22")
    proxy_vm_size  = optional(string, "Standard_B2pts_v2")
  })
  default = null
  validation {
    condition = var.hardened == null || alltrue([for c in try(var.hardened.operator_cidrs, []) :
      can(cidrhost(c, 0)) && can(regex("^[0-9.]+/[0-9]+$", c)) && tonumber(split("/", c)[1]) != 31 &&
      # Two ranges overlap when the shorter prefix gives both the same network
      # (cidrcontains is OpenTofu only).
      !anytrue([for r in ["0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16"] :
        cidrhost("${cidrhost(c, 0)}/${min(tonumber(split("/", r)[1]), tonumber(split("/", c)[1]))}", 0) ==
        cidrhost("${cidrhost(r, 0)}/${min(tonumber(split("/", r)[1]), tonumber(split("/", c)[1]))}", 0)
      ])
    ])
    error_message = "hardened.operator_cidrs: public IPv4 ranges in CIDR form (a single address as /32; the storage firewall does not take /31), never private or reserved ranges."
  }
}

variable "images" {
  description = "Plan API and runner images, each by digest (…@sha256:<digest>)."
  type = object({
    planapi = string
    runner  = string
  })
  # Placeholders until the first signed release is published: public sample
  # images that prove the infrastructure deploys. They do not run plans.
  default = {
    planapi = "mcr.microsoft.com/dotnet/samples@sha256:4682284c8c2f87d426ff2ee27319705af02620e36e486b450ab080d9c83cbad9"
    runner  = "mcr.microsoft.com/k8se/quickstart-jobs@sha256:912ce4be4e9c4eb75cafa3f846d47d8d4ccebde1135c3059d1490d0b8c457187"
  }
  validation {
    condition     = alltrue([for i in [var.images.planapi, var.images.runner] : can(regex("@sha256:[0-9a-f]{64}$", i))])
    error_message = "images: reference each image by digest (…@sha256:<64 hex>), never by a mutable tag."
  }
}

variable "admins" {
  description = "Principals who can see all runs: entra:<object id>."
  type        = list(string)
  default     = []
  validation {
    condition     = alltrue([for p in var.admins : can(regex("^entra:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$", p))])
    error_message = "admins: use entra:<object id> as a lowercase GUID. Entra agent identities (entra:agent:<client id>) and GitHub repositories are always cloud agents and can't be admins."
  }
}

variable "workspaces" {
  description = "Workspaces: state locations, read scopes, developers, third-party credentials, run time limit, and the optional warm runner. See the contract."
  type = map(object({
    state_locations = list(object({
      backend   = string
      account   = optional(string)
      container = optional(string)
      bucket    = optional(string)
      prefix    = optional(string, "")
      # azurerm only: the state account's subscription when it is not this
      # deployment's. This root then grants nothing for the location: the
      # owner of that subscription applies deploy/crosssub/azure-state with
      # this root's crosssub_inputs and workspace_identities outputs.
      subscription_id = optional(string)
    }))
    read_scopes             = optional(list(string), [])
    developers              = optional(list(string), [])
    third_party_credentials = optional(map(string), {})
    extra_read_actions      = optional(list(string), [])
    run_timeout_minutes     = optional(number, 30)
    # Keep one runner of this workspace waiting (FR-059): a Container App with
    # one replica, a fixed monthly cost (docs/cost.md). The job stays the
    # fallback.
    warm_runner = optional(bool, false)
    # Not available, and not part of the workspace record: declared only so
    # that setting it is refused with a clear error (main.tf) rather than
    # silently dropped. Module sources are approved in catalog.module_sources.
    module_source_allowlist = optional(list(string), [])
  }))
  default = {}

  validation {
    condition     = alltrue([for n, _ in var.workspaces : can(regex("^[a-z0-9][a-z0-9-]{1,38}[a-z0-9]$", n))])
    error_message = "workspaces: names use lowercase letters, digits, and hyphens, 3-40 characters."
  }
  validation {
    condition     = alltrue([for w in values(var.workspaces) : length(w.state_locations) > 0])
    error_message = "workspaces: every workspace needs at least one state location."
  }
  validation {
    condition = alltrue(flatten([for w in values(var.workspaces) : [for l in w.state_locations :
      ((l.backend == "azurerm" && can(regex("^[a-z0-9]{3,24}$", l.account)) && can(regex("^[a-z0-9](?:[a-z0-9]|-[a-z0-9]){2,62}$", l.container)) && l.bucket == null) ||
      (l.backend == "gcs" && can(regex("^[a-z0-9][a-z0-9_.-]{1,220}[a-z0-9]$", l.bucket)) && l.account == null && l.container == null)) &&
      (l.prefix == "" || (endswith(l.prefix, "/") && !startswith(l.prefix, "/") && !strcontains(l.prefix, "..")))
    ]]))
    error_message = "workspaces: each state location needs backend = \"azurerm\" with a valid account and container, or backend = \"gcs\" with a bucket (gcs locations also need gcp_state and deploy/crosscloud/azure-host-gcp-state). For either backend the prefix is empty (the whole container or bucket) or ends in \"/\", with no leading \"/\" and no \"..\": \"payments\" would also cover \"payments-old/\"."
  }
  validation {
    condition = alltrue(flatten([for w in values(var.workspaces) : [for l in w.state_locations :
      !can(regex("['\\\\]", l.prefix))
    ]]))
    error_message = "workspaces: a state location prefix may not contain quotes or backslashes."
  }
  validation {
    condition = alltrue(flatten([for w in values(var.workspaces) : [for l in w.state_locations :
      l.subscription_id == null || (l.backend == "azurerm" && can(regex("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$", l.subscription_id)))
    ]]))
    error_message = "workspaces: a state location's subscription_id is set only on an azurerm location in another subscription, as a lowercase GUID (gcs state is in a GCP project: see gcp_state)."
  }
  validation {
    # No two locations overlap: in the same account and container, neither prefix
    # may start with the other (an empty prefix covers the whole container).
    condition = alltrue(flatten([
      for i, a in flatten([for n, w in var.workspaces : [for l in w.state_locations : merge(l, { ws = n })]]) : [
        for j, b in flatten([for n, w in var.workspaces : [for l in w.state_locations : merge(l, { ws = n })]]) :
        i >= j || a.backend != b.backend || a.account != b.account || a.container != b.container || a.bucket != b.bucket ||
        !(startswith(a.prefix, b.prefix) || startswith(b.prefix, a.prefix))
      ]
    ]))
    error_message = "workspaces: two state locations overlap (same account and container, or same bucket, and one prefix starts with the other)."
  }
  validation {
    condition     = alltrue(flatten([for w in values(var.workspaces) : [for p in w.developers : can(regex("^entra:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$", p))]]))
    error_message = "workspaces: developers must be entra:<object id> as a lowercase GUID on the Azure host. An Entra agent identity (entra:agent:<client id>) is always a cloud agent and never gets generate: list it in service_callers."
  }
  validation {
    condition = alltrue(flatten([for w in values(var.workspaces) : [for s in w.read_scopes :
      can(regex("^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$", s)) || can(regex("^/subscriptions/[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}(/resourceGroups/[^/]+)?$", s))
    ]]))
    error_message = "workspaces: read_scopes must be subscription IDs (GUIDs) or /subscriptions/<id>[/resourceGroups/<name>] scopes."
  }
  # extra_read_actions are checked in main.tf (terraform_data.unsupported) by
  # modules/read-actions, the rule the permission drift check also applies.
  # Variable names: UPPER_CASE, or TF_VAR_ followed by an OpenTofu variable
  # name (any case). The runner refuses a credential name
  # (internal/runner/lockdown.go ForbiddenCredential), and this expression
  # refuses exactly the same names, so the mistake shows at plan time and not as
  # a broken run (tests/consistency keeps the two in step). They are the
  # variables that steer the tools, and, in any case, the variables that
  # configure cloud authentication (ARM_*, AZURE_*, MSI_*, IMDS_*, IDENTITY_*,
  # GOOGLE_*, GCLOUD_*, CLOUDSDK_*, GCE_*, AWS_*, ACTIONS_ID_TOKEN_*,
  # SYSTEM_OIDC*, SYSTEM_ACCESSTOKEN): only the platform's own federation sets
  # those, and a stored cloud credential in one would let a plan act as
  # something other than its workspace's read-only identity.
  validation {
    condition = alltrue(flatten([for w in values(var.workspaces) : [for k, v in w.third_party_credentials :
      can(regex("^([A-Z_][A-Z0-9_]*|TF_VAR_[A-Za-z_][A-Za-z0-9_-]*)$", k)) &&
      !can(regex("^(TF_CLI_ARGS|TF_LOG|TF_PLUGIN|TG_|TERRAGRUNT_|GITLEAKS_|GIT_|LD_|DYLD_|SSL_CERT_|CONFTEST_)|^(HOME|PATH|TMPDIR|TF_CLI_CONFIG_FILE|TERRAFORM_CONFIG|TF_DATA_DIR|TF_REATTACH_PROVIDERS|TF_WORKSPACE|TF_IN_AUTOMATION|TF_INPUT|CHECKPOINT_DISABLE|TF_REGISTRY_DISCOVERY_RETRY|TF_REGISTRY_CLIENT_TIMEOUT|TF_PROVIDER_DOWNLOAD_RETRY|NO_COLOR|SHELL|ENV|BASH_ENV|HTTP_PROXY|HTTPS_PROXY|NO_PROXY|http_proxy|https_proxy|no_proxy)$|(?i:^(ARM_|AZURE_|MSI_|IMDS_|IDENTITY_|GOOGLE_|GCLOUD_|CLOUDSDK_|GCE_|AWS_|ACTIONS_ID_TOKEN_|SYSTEM_OIDC)|^(SYSTEM_ACCESSTOKEN)$)", k)) &&
      can(regex("^[0-9a-zA-Z-]{1,127}$", v))
    ]]))
    error_message = "workspaces: third_party_credentials map an environment variable (UPPER_CASE, or TF_VAR_<variable name>) to a Key Vault secret name. Variables that steer the tools (TF_CLI_ARGS*, TF_LOG*, TF_PLUGIN*, TG_*, GIT_*, HOME, PATH, proxies, ...) can't be set, and neither can variables that configure cloud authentication (ARM_*, AZURE_*, MSI_*, IMDS_*, IDENTITY_*, GOOGLE_*, GCLOUD_*, CLOUDSDK_*, GCE_*, AWS_*, ACTIONS_ID_TOKEN_*, SYSTEM_OIDC*, SYSTEM_ACCESSTOKEN): only the platform's own federation sets those, and a stored cloud credential would replace the plan identity's read-only one."
  }
  # One range on both hosts (deploy/gcp uses the same): long enough for a large
  # plan, short enough that a stuck run can't hold a runner and its cost for long.
  validation {
    condition     = alltrue([for w in values(var.workspaces) : w.run_timeout_minutes >= 5 && w.run_timeout_minutes <= 120 && floor(w.run_timeout_minutes) == w.run_timeout_minutes])
    error_message = "workspaces: run_timeout_minutes is a whole number from 5 to 120."
  }
}

variable "trusted_github_repositories" {
  description = "GitHub repositories whose Actions OIDC tokens may run as cloud agents."
  type = list(object({
    owner_id      = string
    repository_id = string
    workspace     = string
    operations    = list(string)
  }))
  default = []
  validation {
    # The Plan API builds the principal github:<owner id>/<repository id> from the
    # token's numeric claims in canonical decimal (internal/auth/github.go), so an
    # ID with a leading zero could never match a token.
    condition = alltrue([for r in var.trusted_github_repositories :
      can(regex("^[1-9][0-9]{0,19}$", r.owner_id)) && can(regex("^[1-9][0-9]{0,19}$", r.repository_id)) &&
      length(r.operations) > 0 && alltrue([for o in r.operations : contains(["plan", "drift"], o)])
    ])
    error_message = "trusted_github_repositories: owner_id and repository_id are GitHub's numeric IDs, without leading zeros; operations are plan and/or drift (generate is never allowed for cloud agents)."
  }
}

variable "service_callers" {
  description = "Non-human Entra callers with quotas: managed identities or service principals (entra:<object id>), or Entra agent identities (entra:agent:<client id>), which the Plan API always treats as cloud agents."
  type = list(object({
    principal      = string
    workspace      = string
    operations     = list(string)
    runs_per_hour  = number
    max_concurrent = number
  }))
  default = []
  validation {
    condition = alltrue([for s in var.service_callers :
      can(regex("^entra:(agent:)?[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$", s.principal)) &&
      s.runs_per_hour > 0 && s.max_concurrent > 0 &&
      length(s.operations) > 0 && alltrue([for o in s.operations : contains(["plan", "drift"], o)])
    ])
    error_message = "service_callers: principal entra:<object id> or entra:agent:<client id> (lowercase GUIDs); positive quotas; operations are plan and/or drift (generate is never allowed for service callers)."
  }
}

variable "rate_limits" {
  description = <<-EOT
    requests_per_minute and max_concurrent_runs: per caller, across workspaces.
    workspace_max_concurrent_runs: most runs one workspace's runner job executes at
    once. service_max_concurrent_per_workspace: unfinished service-caller runs one
    workspace allows at once, across all its service callers; it must stay below
    workspace_max_concurrent_runs so interactive runs always have room.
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
    error_message = "rate_limits: service_max_concurrent_per_workspace must be below workspace_max_concurrent_runs, or scheduled runs could fill a workspace's runner and starve interactive plans."
  }
}

variable "catalog" {
  description = "Approved catalog: providers (defaults to the runner image's mirror, images/runner/providers.hcl; keep it in step if you build a custom image), module sources, data \"http\" hosts, get_env allowlist, extra egress destinations, and data_source_allowlist: data source types the source check refuses by default because they return stored content or secrets (object content, secret versions, Key Vault secrets and certificates) that this deployment allows anyway. A provider that is not listed is denied by the source check."
  type = object({
    providers             = optional(list(string), ["hashicorp/azurerm", "hashicorp/azuread", "hashicorp/google", "hashicorp/random", "hashicorp/null", "hashicorp/time", "hashicorp/http"])
    module_sources        = optional(list(string), [])
    data_http_hosts       = optional(list(string), [])
    env_allowlist         = optional(list(string), [])
    egress_destinations   = optional(list(string), [])
    data_source_allowlist = optional(list(string), [])
  })
  default = {}
  # A data source type is a provider-prefixed name (azurerm_key_vault_secret).
  # terraform_remote_state and external keep rules of their own in the source
  # check and can't be allowed, so naming them is refused rather than ignored.
  validation {
    condition = alltrue([for t in var.catalog.data_source_allowlist :
      can(regex("^[a-z][a-z0-9]*_[a-z0-9_]+$", t)) && !contains(["terraform_remote_state", "external"], t)
    ])
    error_message = "catalog.data_source_allowlist: data source type names such as azurerm_key_vault_secret (lowercase letters, digits, and underscores, with the provider's prefix). terraform_remote_state and external can't be allowed."
  }
}

variable "retention" {
  description = "Days to keep run output (bundles, inputs, and output in storage, and run records) and audit (audit records, and the audit log copy in Log Analytics)."
  type = object({
    output_days = optional(number, 30)
    audit_days  = optional(number, 365)
  })
  default = {}
  # 30-730 is what a Log Analytics workspace can keep (the audit copy); the
  # same range on deploy/gcp.
  validation {
    condition = (var.retention.output_days >= 1 && floor(var.retention.output_days) == var.retention.output_days &&
      var.retention.audit_days >= 30 && var.retention.audit_days <= 730 && floor(var.retention.audit_days) == var.retention.audit_days &&
    var.retention.audit_days >= var.retention.output_days)
    error_message = "retention: output_days is a whole number of at least 1; audit_days a whole number from 30 to 730, and at least output_days."
  }
}

variable "deploy_sample_estate" {
  description = "Deploy the sample estate (modules/sample-estate-azure): state storage with access logs, a stand-in apply identity, a workload resource group, and the workspaces payments-dev and network-prod, with the admins as developers. Apply the units in examples/sample-estate/azure/live to it; see the sample_estate output. Off by default: it makes the deployer the sample's apply identity, which can write sample state, and a default deploy creates nothing that can write state (Principle I). Turn it on to try the platform or run the conformance suite."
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
    error_message = "plan_policy_bundle.source = \"archive\" needs archive.path: the local path of your policy archive, a gzip-compressed tar of .rego files (COPYFILE_DISABLE=1 tar -czf plan-policy.tar.gz -C <policy dir> .)."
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
  description = "Tags added to every resource. app and managed-by are set by the root."
  type        = map(string)
  default     = {}
}

variable "budget" {
  description = "Optional subscription budget with email alerts."
  type = object({
    monthly_amount = number
    alert_emails   = list(string)
  })
  default = null
}

variable "log_daily_cap_gb" {
  description = "Daily ingestion cap of the platform Log Analytics workspace (all API and runner console logs, storage and Key Vault access logs), so a noisy run can't run up cost. The audit copy has its own workspace and cap (audit_log_daily_cap_gb), so reaching this one never stops audit logging."
  type        = number
  default     = 1
  validation {
    condition     = var.log_daily_cap_gb > 0
    error_message = "log_daily_cap_gb must be positive."
  }
}

variable "audit_log_daily_cap_gb" {
  description = "Daily ingestion cap of the audit Log Analytics workspace, which keeps only the Plan API's audit lines (one per request, a few hundred bytes each; the cap counts data after the workspace's filter). Runner and other logs can't fill it; only requests to the API can."
  type        = number
  default     = 1
  validation {
    condition     = var.audit_log_daily_cap_gb > 0
    error_message = "audit_log_daily_cap_gb must be positive."
  }
}

variable "api_max_instances" {
  description = "Upper bound on API replicas."
  type        = number
  default     = 5
  validation {
    condition     = var.api_max_instances >= 1 && var.api_max_instances <= 30 && floor(var.api_max_instances) == var.api_max_instances
    error_message = "api_max_instances must be a whole number from 1 to 30."
  }
}

variable "image_registry" {
  description = "Pull the images from a private Azure Container Registry in this subscription with managed identities: { server = \"<name>.azurecr.io\", id = \"<registry resource ID>\" }. Both images must then be in that registry. Push them there yourself; the root creates no registry."
  type = object({
    server = string
    id     = string
  })
  default = null
  validation {
    condition = var.image_registry == null || (
      can(regex("^[a-z0-9]+\\.azurecr\\.[a-z.]+$", var.image_registry.server)) &&
      can(regex("(?i)^/subscriptions/[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}/resourceGroups/[^/]+/providers/Microsoft\\.ContainerRegistry/registries/[a-z0-9]+$", var.image_registry.id))
    )
    error_message = "image_registry: server is the registry's login server (<name>.azurecr.io) and id its resource ID."
  }
}

variable "image_mirror" {
  description = "Create an Azure Container Registry (Basic, about 5 USD a month) in this subscription whose artifact cache pulls both images from their public registry, and pull them through it. The alternative to image_registry; see the README."
  type        = bool
  default     = false
}

variable "enable_device_code_login" {
  description = "Allow device-code sign-in. Off by default; browser sign-in with PKCE is the default."
  type        = bool
  default     = false
}

variable "api_allowed_cidrs" {
  description = "Optional client IP ranges allowed to reach the API. Empty allows any client; the API authenticates every request. When set, the sweep Logic App's outbound addresses (the region's Logic Apps addresses, shared by every Logic App there) are allowed too, since it calls the API."
  type        = list(string)
  default     = []
  validation {
    condition     = alltrue([for c in var.api_allowed_cidrs : can(cidrhost(c, 0))])
    error_message = "api_allowed_cidrs: each entry must be a CIDR range."
  }
}

variable "key_vault_purge_protection" {
  description = "Key Vault purge protection. Defaults to off on minimal and on for hardened. When on, a destroyed vault stays soft-deleted for 90 days."
  type        = bool
  default     = null
}

variable "enable_agent_id" {
  description = "Create an Entra Agent ID blueprint and agent identity per workspace (modules/azure-agent-id), each a cloud agent of its workspace. Off by default: it needs Microsoft Graph Agent ID permissions (a service principal deployer) or an Agent ID role (a user deployer); see docs/deploy-azure.md."
  type        = bool
  default     = false
}

variable "agent_sponsors" {
  description = "Workspace → sponsor of its agent identity: entra:<object id> of a user, a Microsoft 365 group, or a group with dynamic membership. Required for every workspace when enable_agent_id is on; refused when it is off."
  type        = map(string)
  default     = {}
  validation {
    condition = alltrue([for s in values(var.agent_sponsors) :
      can(regex("^entra:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$", s))
    ])
    error_message = "agent_sponsors: each sponsor is entra:<object id> (a lowercase GUID) of a user or a supported group. Service principals, agent identities, and GitHub repositories can't sponsor an agent identity."
  }
}

variable "gcp_state" {
  description = "Enables GCP state: { project_id, project_number } of the project that holds the workload identity pool and the plan service accounts. Apply deploy/crosscloud/azure-host-gcp-state there with this root's crosscloud_inputs."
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
    error_message = "gcp_state: project_id is a GCP project ID and project_number its number (gcloud projects describe <project> --format='value(projectNumber)')."
  }
}

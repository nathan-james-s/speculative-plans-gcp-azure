locals {
  tags = merge(var.tags, { app = "specplan", "managed-by" = "terraform" })

  key_vault_purge_protection = coalesce(var.key_vault_purge_protection, var.profile == "hardened")

  # The provider's Log Analytics delete (versions.tf): permanent on minimal,
  # soft (14 days) on hardened, whose audit data is kept from deletion.
  log_analytics_permanently_delete = var.profile != "hardened"

  # The adopter's workspaces plus, with deploy_sample_estate, the sample
  # estate's two (payments-dev and network-prod). terraform_data.unsupported
  # refuses an adopter workspace with a sample workspace's name. Everything that
  # reads the workspaces (assignments, callers, state locations, secrets) reads
  # local.workspaces; the workspace modules are split in two blocks (see
  # module.sample_workspace).
  sample_workspace_names = ["network-prod", "payments-dev"]
  sample_workspaces      = merge({}, [for m in module.sample_estate : m.workspaces]...)
  workspaces             = merge(var.workspaces, local.sample_workspaces)

  # model.ApprovedCatalog, for the API's and the runners' SPECPLAN_CATALOG.
  catalog = {
    providers             = var.catalog.providers
    module_sources        = var.catalog.module_sources
    data_http_hosts       = var.catalog.data_http_hosts
    env_allowlist         = var.catalog.env_allowlist
    egress_destinations   = var.catalog.egress_destinations
    data_source_allowlist = var.catalog.data_source_allowlist
  }

  # Assignments as model.Assignment, in the form internal/auth and internal/authz
  # expect (T097): GitHub repositories become github:<owner id>/<repository id>
  # cloud agents; service callers carry their quota, which the Plan API requires
  # (internal/authz/quota.go). An Entra agent identity listed as a service caller
  # is written as a cloud agent, because that is what the Plan API makes of its
  # tokens (internal/auth/entra.go); its quota still applies.
  assignments = {
    for ws, cfg in local.workspaces : ws => concat(
      [for p in cfg.developers : {
        principal   = p
        caller_type = "developer"
        operations  = ["plan", "drift", "generate"]
        quota       = null
      }],
      [for r in var.trusted_github_repositories : {
        principal   = "github:${r.owner_id}/${r.repository_id}"
        caller_type = "cloud_agent"
        operations  = distinct(r.operations)
        quota       = null
      } if r.workspace == ws],
      [for s in var.service_callers : {
        principal   = s.principal
        caller_type = startswith(s.principal, "entra:agent:") ? "cloud_agent" : "service"
        operations  = distinct(s.operations)
        quota       = { runs_per_hour = s.runs_per_hour, max_concurrent = s.max_concurrent }
      } if s.workspace == ws],
    )
  }

  duplicate_assignments = flatten([for ws, as in local.assignments : [
    for p in distinct([for a in as : a.principal]) : "${p} in ${ws}" if length([for a in as : a if a.principal == p]) > 1
  ]])
  # terraform_data.unsupported refuses duplicates with the message above; the
  # workspace modules get the first assignment of each principal so that they
  # don't add a second, less specific error.
  module_assignments = { for ws, as in local.assignments : ws => [
    for p in distinct([for a in as : a.principal]) : [for a in as : a if a.principal == p][0]
  ] }

  # Entra agent identities are named by client ID; the API's caller role is
  # assigned to their service principal's object ID, looked up below.
  agent_client_ids = toset([for s in var.service_callers : trimprefix(s.principal, "entra:agent:") if startswith(s.principal, "entra:agent:")])

  # Entra principals who may get a token for the API at all. What each may do
  # is still decided by the assignments above.
  api_callers = distinct(concat(
    [for p in concat(
      var.admins,
      flatten([for w in values(local.workspaces) : w.developers]),
      [for s in var.service_callers : s.principal if !startswith(s.principal, "entra:agent:")],
    ) : trimprefix(p, "entra:")],
    [for sp in data.azuread_service_principal.agent : sp.object_id],
  ))

  # Every workspace's azurerm state locations, so each workspace module can refuse
  # an overlap with another workspace's (T075).
  state_locations = flatten([for ws, w in local.workspaces : [for l in w.state_locations : {
    workspace = ws
    account   = l.account
    container = l.container
    prefix    = l.prefix
  } if l.backend == "azurerm"]])

  # Subscriptions other than this one that hold azurerm state (a location's
  # subscription_id). This root grants nothing there: their owners apply
  # deploy/crosssub/azure-state with the crosssub_inputs output.
  state_subscriptions = sort(distinct(flatten([for w in values(var.workspaces) : [
    for l in w.state_locations : lower(l.subscription_id)
    if l.backend == "azurerm" && try(lower(l.subscription_id) != lower(var.subscription_id), false)
  ]])))

  secret_names = toset(flatten([for w in values(local.workspaces) : values(w.third_party_credentials)]))

  # extra_read_actions the rule refuses (modules/read-actions), as "<workspace>:
  # <action>". terraform_data.unsupported refuses them with the rule's message;
  # the workspace modules get only the accepted ones, so that their own check
  # doesn't add a second error.
  bad_read_actions = flatten([for ws, w in var.workspaces : [
    for a in w.extra_read_actions : "${ws}: ${a}" if contains(module.read_actions.refused, a)
  ]])
  # The platform storage account is named <compact name><6 random [a-z0-9]>
  # (modules/azure-platform, main.tf and storage.tf); its random part isn't
  # known before the first apply, so a state location whose account has that
  # form is refused. modules/azure-workspace also refuses the real name.
  platform_account_pattern = "^${substr(replace(lower(var.name), "/[^a-z0-9]/", ""), 0, 12)}[a-z0-9]{6}$"
  platform_account_locations = sort(distinct(flatten([for ws, w in var.workspaces : [
    for l in w.state_locations : "${ws}: ${l.account}/${l.container}" if l.backend == "azurerm" && can(regex(local.platform_account_pattern, l.account))
  ]])))

  # Settings the deployment would otherwise drop without a word (the contract:
  # refused rather than ignored). extra_read_actions are granted only in the
  # workspace's read_scopes, so with none they would grant nothing.
  module_source_allowlists     = sort([for ws, w in var.workspaces : ws if length(w.module_source_allowlist) > 0])
  read_actions_without_a_scope = sort([for ws, w in var.workspaces : ws if length(w.extra_read_actions) > 0 && length(w.read_scopes) == 0])

  workspace_configs = { for ws, w in var.workspaces : ws => merge(w, {
    extra_read_actions = [for a in w.extra_read_actions : a if !contains(module.read_actions.refused, a)]
  }) }

  # What every workspace module gets from the platform.
  workspace_platform = {
    resource_group_name            = module.platform.resource_group_name
    location                       = module.platform.location
    suffix                         = module.platform.suffix
    environment_id                 = module.platform.environment_id
    storage_account_id             = module.platform.storage_account_id
    storage_account_name           = module.platform.storage_account_name
    platform_container_name        = module.platform.platform_container_name
    records_table_id               = module.platform.records_table_id
    records_ready                  = module.platform.records_ready
    key_vault_id                   = module.platform.key_vault_id
    secret_ids                     = module.platform.secret_ids
    runner_blob_role_definition_id = module.platform.runner_blob_role_definition_id
    stores                         = module.platform.stores
  }
}

# Reading another tenant object needs directory read access: a user deployer has
# it by default; a service principal deployer needs Application.Read.All. Only
# looked up when an agent identity is a service caller.
data "azuread_service_principal" "agent" {
  for_each  = local.agent_client_ids
  client_id = each.key
}

# The extra_read_actions rule (FR-010, FR-012): an allowlist shared with the
# permission drift check.
module "read_actions" {
  source  = "../../modules/read-actions"
  host    = "azure"
  actions = distinct(flatten([for w in values(var.workspaces) : w.extra_read_actions]))
}

# Features that later tasks add, and inputs that cross variables. Refuse them
# at plan time rather than deploy something that silently lacks them.
resource "terraform_data" "unsupported" {
  lifecycle {
    precondition {
      condition     = length(local.bad_read_actions) == 0
      error_message = "workspaces: extra_read_actions may only be ${module.read_actions.message}. Refused: ${join(", ", local.bad_read_actions)}."
    }
    precondition {
      condition     = length(local.platform_account_locations) == 0
      error_message = "workspaces: a state location's account has the form of the platform's own storage account (the name's first 12 letters and digits, then 6 random characters), which holds every run's inputs and output: ${join(", ", local.platform_account_locations)}. Keep state in a storage account of its own, named otherwise."
    }
    precondition {
      condition     = length(local.read_actions_without_a_scope) == 0
      error_message = "workspaces: extra_read_actions are granted only in the workspace's read_scopes, and these workspaces have none, so the actions would grant nothing: ${join(", ", local.read_actions_without_a_scope)}. Add read_scopes or remove extra_read_actions."
    }
    precondition {
      condition     = length(local.module_source_allowlists) == 0
      error_message = "workspaces.*.module_source_allowlist is not available (nothing enforces a per-workspace list); put module sources in catalog.module_sources: ${join(", ", local.module_source_allowlists)}."
    }
    precondition {
      condition     = var.profile == "hardened" || var.hardened == null
      error_message = "hardened: these settings apply to profile = \"hardened\" only; remove them or set the profile."
    }
    precondition {
      condition     = var.profile == "minimal" || length(try(var.hardened.operator_cidrs, [])) > 0
      error_message = "profile = \"hardened\" needs hardened.operator_cidrs: the public address ranges you apply Terraform from. The platform storage account refuses every other network but the environment's subnet, and Terraform writes the registry records there."
    }
    precondition {
      condition     = !(var.image_mirror && var.image_registry != null)
      error_message = "image_mirror and image_registry are alternatives: image_mirror creates a registry that caches the public images; image_registry uses a registry you already have and have pushed the images to. Set one of them."
    }
    precondition {
      condition = var.image_registry == null || alltrue([
        for i in [var.images.planapi, var.images.runner] : startswith(i, "${var.image_registry.server}/")
      ])
      error_message = "image_registry is set, so images.planapi and images.runner must both be in that registry (<server>/<repository>@sha256:<digest>)."
    }
    precondition {
      condition = !var.image_mirror || !anytrue([
        for i in [var.images.planapi, var.images.runner] : can(regex("^[^/]+\\.azurecr\\.", i))
      ])
      error_message = "image_mirror pulls public images through a new registry; images already in an Azure Container Registry need image_registry instead."
    }
    precondition {
      condition     = var.profile == "hardened" || length(var.catalog.egress_destinations) == 0
      error_message = "catalog.egress_destinations needs profile = \"hardened\": the minimal profile has no runner egress allowlist to extend (see the README). Leave it empty or use the hardened profile."
    }
    precondition {
      condition     = length(local.bad_egress_destinations) == 0
      error_message = "catalog.egress_destinations: exact, lowercase host names (api.example.com), reached on port 443; no wildcards, IP addresses, ports, or schemes. List each name a provider calls. Refused: ${join(", ", local.bad_egress_destinations)}."
    }
    precondition {
      condition     = var.enable_agent_id || length(var.agent_sponsors) == 0
      error_message = "agent_sponsors is used only with enable_agent_id = true. Set enable_agent_id or remove agent_sponsors."
    }
    precondition {
      condition     = !var.enable_agent_id || length(local.workspaces) > 0
      error_message = "enable_agent_id creates one agent identity per workspace; define at least one workspace."
    }
    precondition {
      condition     = !var.enable_agent_id || length(local.agent_id_unsponsored) == 0
      error_message = "enable_agent_id: every workspace needs a human sponsor in agent_sponsors. Missing: ${join(", ", local.agent_id_unsponsored)}."
    }
    precondition {
      condition     = length(setsubtract(keys(var.agent_sponsors), keys(local.workspaces))) == 0
      error_message = "agent_sponsors may only name workspaces defined in workspaces (or the sample workspaces): ${join(", ", sort(setsubtract(keys(var.agent_sponsors), keys(local.workspaces))))}."
    }
    precondition {
      condition     = var.gcp_state != null || !anytrue(flatten([for w in values(local.workspaces) : [for l in w.state_locations : l.backend == "gcs"]]))
      error_message = "A workspace has gcs state locations: set gcp_state and apply deploy/crosscloud/azure-host-gcp-state with this root's crosscloud_inputs."
    }
    precondition {
      condition = alltrue([for w in concat(
        [for r in var.trusted_github_repositories : r.workspace],
        [for s in var.service_callers : s.workspace],
      ) : contains(keys(local.workspaces), w)])
      error_message = "trusted_github_repositories and service_callers may only name workspaces defined in workspaces."
    }
    precondition {
      condition     = !var.deploy_sample_estate || length(setintersection(keys(var.workspaces), local.sample_workspace_names)) == 0
      error_message = "With deploy_sample_estate = true the root adds the sample workspaces ${join(" and ", local.sample_workspace_names)}; rename your workspace ${join(", ", setintersection(keys(var.workspaces), local.sample_workspace_names))} or set deploy_sample_estate = false."
    }
    precondition {
      condition     = var.deploy_sample_estate || !var.sample_estate_warm_runner
      error_message = "sample_estate_warm_runner turns on the sample estate's warm runner and needs deploy_sample_estate = true; for your own workspaces set workspaces.<name>.warm_runner."
    }
    precondition {
      condition     = length(local.duplicate_assignments) == 0
      error_message = "A principal may have only one assignment per workspace (across developers, trusted_github_repositories, and service_callers): ${join(", ", local.duplicate_assignments)}."
    }
  }
}

# A third-party credential mapped to TF_VAR_<name> becomes an OpenTofu input
# variable, which the workspace's code can copy anywhere: into a resource
# argument, an output, or a string it changes, and redaction recognizes only
# the exact value and its common encodings. A warning, not a refusal: some
# providers read a credential only from a variable. The adopter's workspaces
# only: the sample estate maps its planted secret to TF_VAR_DB_PASSWORD on
# purpose, as the value the conformance suite's redaction attacks look for.
locals {
  tf_var_credentials = sort(flatten([for ws, w in var.workspaces : [
    for k, v in w.third_party_credentials : "${ws}: ${k} (secret ${v})" if startswith(k, "TF_VAR_")
  ]]))
}

check "third_party_credentials_as_tf_var" {
  assert {
    condition     = length(local.tf_var_credentials) == 0
    error_message = "These third-party credentials are mapped to TF_VAR_ variables: ${join(", ", local.tf_var_credentials)}. Any developer of the workspace can read such a value in plan output: the code they submit can copy the variable into an output or a resource argument, and transform it so that redaction no longer recognizes it. Prefer the provider's own environment variable (for example MONGODB_ATLAS_PRIVATE_KEY), which HCL can't read; see docs/operations.md, Third-party credentials."
  }
}

module "platform" {
  source = "../../modules/azure-platform"

  name                  = var.name
  location              = var.location
  profile               = var.profile
  tenant_id             = var.tenant_id
  subscription_id       = var.subscription_id
  tags                  = local.tags
  planapi_image         = var.images.planapi
  runner_image          = var.images.runner
  image_registry        = var.image_registry
  image_mirror          = var.image_mirror
  admins                = var.admins
  api_callers           = local.api_callers
  github_issuer_enabled = length(var.trusted_github_repositories) > 0
  rate_limits = {
    requests_per_minute                  = var.rate_limits.requests_per_minute
    max_concurrent_runs                  = var.rate_limits.max_concurrent_runs
    service_max_concurrent_per_workspace = var.rate_limits.service_max_concurrent_per_workspace
  }
  catalog                    = local.catalog
  retention                  = { output_days = var.retention.output_days, audit_days = var.retention.audit_days }
  log_daily_cap_gb           = var.log_daily_cap_gb
  audit_log_daily_cap_gb     = var.audit_log_daily_cap_gb
  api_max_instances          = var.api_max_instances
  api_allowed_cidrs          = var.api_allowed_cidrs
  key_vault_purge_protection = local.key_vault_purge_protection
  enable_device_code_login   = var.enable_device_code_login
  secret_names               = local.secret_names
  budget                     = var.budget
  # The adopter's policy archive (plan_policy_bundle.source = "archive"),
  # uploaded to platform storage; null keeps the policy in the runner image.
  plan_policy_archive = var.plan_policy_bundle.source == "archive" ? {
    path   = var.plan_policy_bundle.archive.path
    sha256 = var.plan_policy_bundle.archive.sha256
  } : null
  network = var.profile == "hardened" ? {
    subnet_id      = module.hardened[0].environment_subnet_id
    operator_cidrs = try(var.hardened.operator_cidrs, [])
  } : null

  depends_on = [terraform_data.unsupported, module.preflight]
}

# ------------------------------------------------------------- hardened profile

# The hardened profile's network and egress proxy (modules/azure-hardened): a
# virtual network for the environment, every outbound connection through a
# proxy VM that allows only the names below, and Storage and Key Vault service
# endpoints so the platform's storage and vault refuse other networks.
locals {
  # The same rule modules/azure-hardened applies to allowed_names; refused here
  # with one message, and left out of what the module gets.
  bad_egress_destinations = [for n in var.catalog.egress_destinations : n
    if !(length(n) <= 253 && can(regex("^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$", n)))
  ]

  # Registries the environment pulls the two images from, and where each serves
  # its layers. A registry in the platform's region serves layers from Azure
  # Storage, which the Storage service endpoint reaches without the proxy.
  image_hosts = distinct([for i in values(module.platform.images) : split("/", i)[0]])
  image_layer_hosts = {
    "ghcr.io"   = ["pkg-containers.githubusercontent.com"]
    "docker.io" = ["registry-1.docker.io", "auth.docker.io", "production.cloudflare.docker.com"]
  }

  gcp_state_names = ["sts.googleapis.com", "iamcredentials.googleapis.com", "storage.googleapis.com", "oauth2.googleapis.com"]

  egress_names = distinct(concat(
    local.image_hosts,
    flatten([for h in local.image_hosts : lookup(local.image_layer_hosts, h, [])]),
    # State accounts by name: a runner reads its workspace's state there. One in
    # the platform's region is reached through the service endpoint anyway.
    [for l in local.state_locations : "${l.account}.blob.core.windows.net"],
    # The Plan API fetches GitHub's OIDC keys to check cloud agents' tokens.
    length(var.trusted_github_repositories) > 0 ? ["token.actions.githubusercontent.com"] : [],
    # gcs state (gcp_state): the runner exchanges its Entra token at Google's
    # STS, impersonates the workspace's service account through IAM
    # Credentials, and reads state from Cloud Storage
    # (internal/cloud/azure/identity.go, PrepareGCP and gcsClient); OAuth 2.0 is
    # Google's token endpoint, which Google's client libraries may also call.
    # Google APIs a refresh reads (compute.googleapis.com, ...) are the
    # adopter's to list in catalog.egress_destinations.
    var.gcp_state != null ? local.gcp_state_names : [],
    [for n in var.catalog.egress_destinations : n if !contains(local.bad_egress_destinations, n)],
  ))
}

module "hardened" {
  source = "../../modules/azure-hardened"
  count  = var.profile == "hardened" ? 1 : 0

  name                = var.name
  resource_group_name = module.platform.resource_group_name
  location            = var.location
  tags                = local.tags
  address_space       = try(var.hardened.address_space, "10.90.0.0/22")
  proxy_vm_size       = try(var.hardened.proxy_vm_size, "Standard_B2pts_v2")
  allowed_names       = local.egress_names

  depends_on = [terraform_data.unsupported]
}

module "workspace" {
  source   = "../../modules/azure-workspace"
  for_each = var.workspaces

  name                  = var.name
  workspace             = each.key
  config                = local.workspace_configs[each.key]
  other_state_locations = [for l in local.state_locations : l if l.workspace != each.key]
  assignments           = local.module_assignments[each.key]
  profile               = var.profile
  subscription_id       = var.subscription_id
  runner_image          = module.platform.images.runner
  image_registry        = module.platform.image_registry
  max_concurrent_runs   = var.rate_limits.workspace_max_concurrent_runs
  catalog               = local.catalog
  plan_policy_blocking  = var.plan_policy_bundle.blocking
  plan_policy_archive   = module.platform.plan_policy_archive
  tags                  = local.tags
  platform              = local.workspace_platform
  gcp_state             = var.gcp_state
  warm_runner           = each.value.warm_runner
}

# ---------------------------------------------------------------- sample estate

# The sample estate (contracts/deploy-variables.md, deploy_sample_estate):
# modules/sample-estate-azure, with state storage shared by the workspaces
# payments-dev and network-prod under their own prefixes, its access logs, the
# stand-in apply identity, and the workload resource group the units manage.
# The admins are developers of both workspaces, so they can plan the sample; the
# deployer may apply the units (write their state, change the workload group).
# Nothing in it is granted to a platform identity except, through the workspace
# modules, read access to each workspace's own prefix and Reader on the
# workload group for payments-dev.
#
# Not here: the conformance suite's test issuer and callers (the module's
# conformance = true). Their object IDs exist only after they are created, and
# the platform keys its callers and assignment records by principal, so they
# can't be assigned in the same plan. The suite keeps its own estate root
# (examples/sample-estate/azure) beside a deployment with this turned off. The
# third sample workspace, estate-reader (read scope: the subscription), comes
# with conformance too, and so reaches a conformance deployment through that
# root's workspaces output, passed in as this root's workspaces; it is of no
# use without the test issuer, so no switch here adds it.
#
# No planted secret is generated (generate_planted_secret = false), so this
# root's state holds no secret value; whoever applies the units picks one and
# sets it in Key Vault (see the sample_estate output and the README).
data "azuread_client_config" "deployer" {
  count = var.deploy_sample_estate ? 1 : 0
}

locals {
  sample_apply_principals = [for d in data.azuread_client_config.deployer : d.object_id]

  # The deployer as a caller of the platform: an admin (so a developer of both
  # sample workspaces) or a developer. With the sample estate it can also write
  # the sample's state, and as Owner it can write anything.
  sample_deployer_callers = [for id in local.sample_apply_principals : "entra:${lower(id)}"
    if contains(concat(var.admins, flatten([for w in values(var.workspaces) : w.developers])), "entra:${lower(id)}")
  ]
}

# A warning, not a refusal: the sample estate is for evaluation, and the
# quickstart signs in as the deployer. The permission check (FR-048) reports a
# caller that can write state, so the deploy validation takes the deployer out
# of the callers before it runs the conformance suite.
check "sample_estate_deployer_is_not_a_caller" {
  assert {
    condition     = length(local.sample_deployer_callers) == 0
    error_message = "deploy_sample_estate makes the deployer the sample's apply identity (it can write the sample state), and the deployer is also a caller of the platform (${join(", ", local.sample_deployer_callers)}, in admins or developers). That is fine for evaluation. A caller who can write state is what the permission check reports, so take the deployer out of admins and developers before running the conformance suite, and never keep this setup for real use."
  }
}

module "sample_estate" {
  source = "../../modules/sample-estate-azure"
  count  = var.deploy_sample_estate ? 1 : 0

  name                    = var.name
  subscription_id         = var.subscription_id
  location                = var.location
  tags                    = local.tags
  developers              = var.admins
  other_developers        = var.admins
  apply_principals        = local.sample_apply_principals
  generate_planted_secret = false
  conformance             = false
  warm_runner             = var.sample_estate_warm_runner

  # Not on terraform_data.unsupported, which reads this module's workspaces; its
  # preconditions are checked at plan time anyway.
  depends_on = [module.preflight]
}

# The sample workspaces' modules look up the estate's state account by name
# (data.azurerm_resources in modules/azure-workspace), which fails while the
# account doesn't exist yet. They depend on this, so their lookup is deferred to
# the apply whenever this is (re)created, which is only when the state account
# or the workload group is: on the first apply, and not on a later plan of an
# unchanged estate. The wait gives Azure Resource Manager's resource list time
# to show a new account. The adopter's own workspaces stay in module.workspace
# and never depend on the sample estate.
resource "time_sleep" "sample_estate_ready" {
  count           = var.deploy_sample_estate ? 1 : 0
  create_duration = "30s"
  triggers = {
    state_account_id = module.sample_estate[0].state.account_id
    workload_id      = module.sample_estate[0].workload_resource_group.id
  }
}

module "sample_workspace" {
  source   = "../../modules/azure-workspace"
  for_each = local.sample_workspaces

  name                  = var.name
  workspace             = each.key
  config                = each.value
  other_state_locations = [for l in local.state_locations : l if l.workspace != each.key]
  assignments           = local.module_assignments[each.key]
  profile               = var.profile
  subscription_id       = var.subscription_id
  runner_image          = module.platform.images.runner
  image_registry        = module.platform.image_registry
  max_concurrent_runs   = var.rate_limits.workspace_max_concurrent_runs
  catalog               = local.catalog
  plan_policy_blocking  = var.plan_policy_bundle.blocking
  plan_policy_archive   = module.platform.plan_policy_archive
  tags                  = local.tags
  platform              = local.workspace_platform
  gcp_state             = var.gcp_state
  warm_runner           = try(each.value.warm_runner, false)

  depends_on = [time_sleep.sample_estate_ready]
}

# ------------------------------------------------------------- Entra Agent ID

# enable_agent_id (FR-025, research.md R13): per workspace, an agent identity
# blueprint and one agent identity, sponsored by the workspace's entry in
# agent_sponsors, assigned as a cloud agent of that workspace only, with plan and
# drift. Off by default because it needs Graph Agent ID permissions the default
# deploy doesn't. The module gets only the workspaces that have a well-formed
# sponsor, so that a missing one is refused once, by terraform_data.unsupported,
# rather than again by the module.
locals {
  agent_id_unsponsored = sort(setsubtract(keys(local.workspaces), keys(var.agent_sponsors)))
  agent_id_sponsors = { for ws, s in var.agent_sponsors : ws => s
    if contains(keys(local.workspaces), ws) && can(regex("^entra:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$", s))
  }
}

module "agent_id" {
  source = "../../modules/azure-agent-id"
  count  = var.enable_agent_id ? 1 : 0

  name       = var.name
  workspaces = keys(local.agent_id_sponsors)
  sponsors   = local.agent_id_sponsors
  api        = module.platform.api_principal
  records = {
    table_id = module.platform.records_table_id
    ready    = module.platform.records_ready
  }
  tags = local.tags

  depends_on = [terraform_data.unsupported, module.preflight]
}

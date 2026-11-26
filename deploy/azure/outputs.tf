output "api_url" {
  description = "Pass to `iac login`."
  value       = module.platform.api_url
}

output "login_config" {
  description = "Client IDs, host kind, and the approved catalog the CLI needs (`iac login --from`)."
  value = merge(module.platform.login_config, {
    # The CLI's local source check uses the same catalog as the runner, without
    # egress_destinations, which only the host enforces.
    catalog = {
      providers             = local.catalog.providers
      module_sources        = local.catalog.module_sources
      data_http_hosts       = local.catalog.data_http_hosts
      env_allowlist         = local.catalog.env_allowlist
      data_source_allowlist = local.catalog.data_source_allowlist
    }
  })
}

output "workspace_identities" {
  description = "Per workspace: the plan identity and its state grants."
  value = { for ws, m in merge(module.workspace, module.sample_workspace) : ws => {
    principal_id = m.identity.principal_id
    client_id    = m.identity.client_id
    queue        = m.queue_name
    job          = m.job_name
    # Scope, role, and ABAC condition of each state grant, for review.
    state_access = m.state_access
    # State in another subscription: granted there by deploy/crosssub/azure-state
    # with this role and condition, never by this root.
    external_state = m.external_state
  } }
}

output "crosssub_inputs" {
  description = "Per subscription other than this one that holds azurerm state of a workspace: the values for deploy/crosssub/azure-state (with workspace_identities), which that subscription's owner applies. Null when all azurerm state is in this subscription. Names and IDs only, no secret."
  value = length(local.state_subscriptions) == 0 ? null : { for sub in local.state_subscriptions : sub => {
    subscription_id          = sub
    tenant_id                = var.tenant_id
    platform_subscription_id = lower(var.subscription_id)
    state_locations = { for ws, m in merge(module.workspace, module.sample_workspace) : ws => [
      for l in m.external_state : { account = l.account, container = l.container, prefix = l.prefix } if l.subscription_id == sub
    ] if anytrue([for l in m.external_state : l.subscription_id == sub]) }
  } }
}

output "crosscloud_inputs" {
  description = "Values for deploy/crosscloud/azure-host-gcp-state (its crosscloud_inputs variable), or null without gcp_state. Names and IDs only, no secret."
  value = var.gcp_state == null ? null : {
    name           = var.name
    tenant_id      = var.tenant_id
    project_id     = var.gcp_state.project_id
    project_number = var.gcp_state.project_number
    # The same for every workspace (modules/azure-workspace/gcp_state.tf).
    audience    = "api://${var.tenant_id}/${var.name}-gcp-${module.platform.suffix}"
    pool_id     = "${var.name}-az-${module.platform.suffix}"
    provider_id = "entra"
    workspaces = { for ws, m in merge(module.workspace, module.sample_workspace) : ws => {
      principal_id       = m.gcp_federation.principal_id
      service_account_id = m.gcp_federation.service_account_id
      state_locations    = m.gcp_federation.state_locations
    } if m.gcp_federation != null }
  }
}

output "sample_estate" {
  description = "Paths and names used by the quickstart and conformance suite, or null without deploy_sample_estate."
  value = var.deploy_sample_estate ? {
    # The units, relative to the repository root. Copy them and replace each key
    # of substitutions with its value.
    units                   = "examples/sample-estate/azure/live"
    substitutions           = module.sample_estate[0].substitutions
    state                   = module.sample_estate[0].state
    workload_resource_group = module.sample_estate[0].workload_resource_group
    apply_identity          = module.sample_estate[0].apply_identity
    access_logs             = module.sample_estate[0].access_logs
    workspaces = { for ws in local.sample_workspace_names : ws => {
      state_locations = local.sample_workspaces[ws].state_locations
      principal_id    = module.sample_workspace[ws].identity.principal_id
      client_id       = module.sample_workspace[ws].identity.client_id
    } }
    # The Key Vault secret the runner loads into the app unit's DB_PASSWORD.
    # The root creates it without a value; pick one and set it before planning.
    planted_secret = {
      name         = module.sample_estate[0].planted_secret_name
      key_vault    = basename(module.platform.key_vault_id)
      key_vault_id = module.platform.key_vault_id
      variable     = "TF_VAR_DB_PASSWORD"
      unit         = "live/payments-dev/app"
    }
    # The conformance suite's test issuer and callers are not created by this
    # root (see main.tf); the suite uses examples/sample-estate/azure.
    conformance = null
  } : null
}

output "warm_runners" {
  description = "Per workspace whose warm_runner is on: its kind, its Container App's name and ID, and its fixed monthly cost. Null when no workspace has one."
  value       = length(local.warm_runners) == 0 ? null : local.warm_runners
}

locals {
  # One replica of 1 vCPU and 2 GiB, all month (730 hours), at Container Apps'
  # Consumption prices in East US (retail prices, November 2026): idle, 0.000003
  # USD per vCPU-second and per GiB-second; active, 0.000024 USD per
  # vCPU-second and 0.000003 per GiB-second. docs/cost.md.
  warm_runner_monthly_cost = "about 23.65 USD a month (one replica of 1 vCPU and 2 GiB at Container Apps' idle rate, East US list prices) while it waits, which is almost all the time; 78.84 USD if it were billed at the active rate all month. Each run it serves is billed like a job execution."
  warm_runners = { for ws, m in merge(module.workspace, module.sample_workspace) : ws => merge(m.warm_runner, {
    fixed_monthly_cost = local.warm_runner_monthly_cost
  }) if m.warm_runner != null }
}

output "estimated_idle_cost" {
  description = "Idle cost note."
  value       = "${var.profile == "hardened" ? "hardened profile, idle: about 30 USD a month with the default proxy size, almost all fixed: the environment's load balancer (0.025 USD an hour, about 18.25 USD a month) and public IP (0.005 USD an hour, about 3.65 USD a month), which Azure adds to a custom-network environment; the proxy VM (Standard_B2pts_v2: 0.0084 USD an hour, about 6.13 USD a month; ${try(var.hardened.proxy_vm_size, "Standard_B2pts_v2")} here) and its disk (about 1.54 USD a month); plus everything the minimal profile has: " : ""}minimal profile, idle: about 0.07 USD a month per workspace for its runner job's queue polling, plus about 0.25 GB of access logs per workspace a month (free up to 5 GB a month per billing account, then 2.30 USD per GB), about 0.05 USD a month for the sweep trigger (Logic App actions past the free 4,000), and cents a month to keep a year of audit lines. Nothing is billed by the hour${var.image_mirror ? " except the image mirror (ACR Basic, 0.1666 USD a day, about 5.07 USD a month)" : ""}${length(local.warm_runners) > 0 ? "; each warm runner (warm_runners output: ${join(", ", sort(keys(local.warm_runners)))}) adds ${local.warm_runner_monthly_cost}" : ""}${var.deploy_sample_estate ? "; the sample estate adds its two workspaces (counted as above) and cents a month of state storage and access logs" : ""}. See deploy/azure/README.md and docs/cost.md."
}

output "images_are_placeholders" {
  description = "True while the default placeholder images are deployed; they do not run the platform."
  # The defaults of var.images: Microsoft's public samples, not platform images.
  value = (strcontains(var.images.planapi, "mcr.microsoft.com/dotnet/samples@") ||
  strcontains(var.images.runner, "mcr.microsoft.com/k8se/quickstart-jobs@"))
}

output "resource_group_name" {
  description = "The platform's resource group."
  value       = module.platform.resource_group_name
}

output "agent_identities" {
  description = "With enable_agent_id, per workspace: the agent identity's client ID, principal, and sponsor, and its blueprint (add your agent runtime's credential to it). Null otherwise."
  value       = var.enable_agent_id ? module.agent_id[0].identities : null
}

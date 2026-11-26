output "api_url" {
  description = "Passed to `iac login`."
  value       = module.platform.api_url
}

output "login_config" {
  description = "What the CLI needs: sign-in settings and the approved catalog. Sensitive because it can carry the Desktop OAuth client's secret; read it with `terraform output -json login_config`."
  # Always sensitive: Terraform can't make an output sensitive only when the
  # secret is set.
  sensitive = true
  value = merge(
    {
      host            = "gcp"
      api_url         = module.platform.api_url
      project_id      = var.project_id
      oauth_client_id = var.oauth_client_id
      # Without oauth_client_id the CLI uses `gcloud auth print-identity-token`,
      # whose audience is gcloud's own client (research.md R14).
      sign_in = var.oauth_client_id != "" ? "oauth_pkce" : "gcloud_identity_token"
      catalog = local.login_catalog
    },
    # Google's token endpoint wants the Desktop client's secret even with PKCE.
    var.oauth_client_secret == "" ? {} : { oauth_client_secret = var.oauth_client_secret },
  )
}

output "workspace_identities" {
  description = "Per workspace: the plan identity's service account, to grant read access to state and scopes the platform doesn't own."
  value = { for ws, m in module.workspace : ws => {
    service_account = m.service_account
    member          = "serviceAccount:${m.service_account}"
    unique_id       = m.service_account_unique_id
    job             = m.job
  } }
}

output "crosscloud_inputs" {
  description = "Values for deploy/crosscloud/gcp-host-azure-state."
  value = {
    project_id     = var.project_id
    project_number = data.google_project.this.number
    azure_state    = var.azure_state
    # Federation subject per workspace (research.md R26).
    workspace_subjects = { for ws, m in module.workspace : ws => m.service_account_unique_id }
    # What deploy/crosscloud/gcp-host-azure-state binds: each workspace with
    # azurerm state, its subject, and those locations.
    name       = var.name
    workspaces = { for ws, m in module.workspace : ws => m.azure_federation if m.azure_federation != null }
  }
}

output "sample_estate" {
  description = "Paths and names used by the quickstart and conformance suite, or null without deploy_sample_estate."
  value = var.deploy_sample_estate ? {
    # The units, relative to the repository root; copy them and replace the
    # placeholders in substitutions.
    units                 = "examples/sample-estate/gcp/live"
    substitutions         = module.sample_estate[0].substitutions
    bucket                = module.sample_estate[0].bucket
    apply_service_account = module.sample_estate[0].apply_service_account
    workspaces = { for ws in local.sample_workspace_names : ws => {
      state_locations = module.sample_estate[0].state_locations[ws]
      service_account = module.workspace[ws].service_account
    } }
    planted_secret = module.sample_estate[0].planted_secret
    test_callers   = module.sample_estate[0].conformance
  } : null
}

locals {
  # A warm runner is one worker pool instance of its workspace's
  # warm_runner_size, all month (2,628,000 seconds), at Cloud Run's worker pool
  # list prices (no free tier): Tier 1 regions 0.000011244 USD per vCPU-second
  # and 0.000001235 per GiB-second; Tier 2 0.000013492 and 0.000001482
  # (docs/cost.md).
  warm_monthly_cost = { for ws, m in module.workspace : ws => format(
    "about %d USD a month at list price in Tier 1 regions such as us-central1 (about %d USD in Tier 2 regions): one worker pool instance with %s vCPU and %s, all month, no free tier; Pub/Sub offers fall within its free 10 GiB a month (docs/cost.md)",
    floor(2628000 * (tonumber(m.warm_runner.cpu) * 0.000011244 + m.warm_runner.memory_gib * 0.000001235) + 0.5),
    floor(2628000 * (tonumber(m.warm_runner.cpu) * 0.000013492 + m.warm_runner.memory_gib * 0.000001482) + 0.5),
    m.warm_runner.cpu, m.warm_runner.memory,
  ) if m.warm_runner != null }
}

output "warm_runners" {
  description = "Per workspace with warm_runner on: the warm instance's kind and name, and its fixed monthly cost; null when no workspace has one."
  value = length(local.warm_workspaces) == 0 ? null : { for ws, m in module.workspace : ws => {
    kind               = m.warm_runner.kind
    name               = m.warm_runner.name
    topic              = m.warm_runner.topic
    subscription       = m.warm_runner.subscription
    fixed_monthly_cost = local.warm_monthly_cost[ws]
  } if m.warm_runner != null }
}

output "estimated_idle_cost" {
  description = "Idle cost note."
  value       = "${length(local.warm_workspaces) == 0 ? "" : "Warm runners, on top of the following: ${join("; ", [for ws in local.warm_workspaces : "${ws}, ${local.warm_monthly_cost[ws]}"])}. "}${local.hardened ? "Hardened profile idle cost is about 10.4 USD a month at list price (730 hours, us-central1): the minimal profile's fixed charge (below) plus the egress proxy, 10.16 USD: an e2-micro VM (about 6.11 USD; one e2-micro a month is in Compute Engine's free tier), its external address (about 3.65 USD after 720 free hours a month), and a 10 GB standard boot disk (0.40 USD after 30 free GB). " : ""}Minimal profile idle cost is about 0.20-1 USD a month: a private Cloud DNS zone (about 0.20 USD), plus storage and logs within free tiers at low volume. Cloud Run, Firestore, and Secret Manager charge only when used. The sweep trigger is one Cloud Scheduler job (3 jobs a month free per billing account, then 0.10 USD a job), and a year of audit lines in their log bucket is well under a cent a month.${var.image_mirror ? " The image mirror has no fixed charge: Artifact Registry storage above 0.5 GB is 0.10 USD per GB a month." : ""} See deploy/gcp/README.md."
}

output "images_are_placeholders" {
  description = "True while the default placeholder images are deployed; they do not run the platform."
  value       = strcontains(var.images.planapi, "cloudrun/container/") || strcontains(var.images.runner, "cloudrun/container/")
}

output "integration_test_env" {
  description = "Environment for internal/cloud/gcp's integration test (needs workspaces ws-a and ws-b)."
  value = {
    SPECPLAN_GCP_IT_PROJECT  = var.project_id
    SPECPLAN_GCP_IT_DATABASE = module.platform.database
    SPECPLAN_GCP_IT_BUCKET   = module.platform.bucket
    SPECPLAN_GCP_IT_DISPATCH = module.platform.stores.dispatch
  }
}

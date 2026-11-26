# GCP-hosted speculative plan platform. One apply into one project.

locals {
  labels = merge(var.tags, {
    app        = "specplan"
    managed-by = "terraform"
  })

  # The adopter's workspaces plus, with deploy_sample_estate, the sample
  # estate's two (payments-dev and network-prod). terraform_data.validation
  # refuses an adopter workspace with a sample workspace's name.
  sample_workspace_names = ["network-prod", "payments-dev"]
  workspaces             = merge(var.workspaces, [for m in module.sample_estate : m.workspaces]...)
  # Workspaces whose warm runner is on (modules/gcp-workspace, warm.tf). The
  # sample's come from sample_estate_warm_runner, known before the sample
  # estate exists, so the platform module does not wait for it.
  warm_workspaces = sort(concat(
    [for ws, w in var.workspaces : ws if w.warm_runner],
    var.deploy_sample_estate && var.sample_estate_warm_runner ? ["payments-dev"] : [],
  ))
  # Who may act as the sample's apply identity and test callers: the deployer,
  # from the preflight's read of its identity.
  sample_impersonators = local.deployer_email == "-" ? [] : [
    "${endswith(local.deployer_email, ".gserviceaccount.com") ? "serviceAccount" : "user"}:${local.deployer_email}"
  ]

  # gcloud's own OAuth client: the audience of `gcloud auth print-identity-token`
  # (research.md R14, the default developer sign-in).
  gcloud_client_id = "32555940559.apps.googleusercontent.com"
  api_url          = "https://${var.name}-api-${data.google_project.this.number}.${var.region}.run.app"

  issuers = concat(
    [{
      issuer = "https://accounts.google.com"
      kind   = "google"
      # Developers: the adopter's OAuth client when set, and gcloud's own client
      # unless allow_gcloud_sign_in is false. Service callers: Google-signed ID
      # tokens whose audience is the API URL.
      audiences = concat(
        var.oauth_client_id != "" ? [var.oauth_client_id] : [],
        var.allow_gcloud_sign_in ? [local.gcloud_client_id] : [],
        [local.api_url],
      )
    }],
    length(var.trusted_github_repositories) == 0 ? [] : [{
      issuer    = "https://token.actions.githubusercontent.com"
      kind      = "github"
      audiences = [local.api_url]
    }],
  )

  # Control-plane reads for refresh. No object, document, or secret payload reads
  # (docs/spikes/gcp-readonly-plan.md). Adopters add more per workspace with
  # extra_read_actions.
  base_read_permissions = [
    "resourcemanager.projects.get",
    "resourcemanager.projects.getIamPolicy",
    "serviceusage.services.get",
    "serviceusage.services.list",
    "iam.roles.get",
    "iam.roles.list",
    "iam.serviceAccounts.get",
    "iam.serviceAccounts.getIamPolicy",
    "iam.serviceAccounts.list",
    "storage.buckets.get",
    "storage.buckets.getIamPolicy",
    "storage.buckets.list",
    "storage.managedFolders.get",
    "storage.managedFolders.getIamPolicy",
    "secretmanager.secrets.get",
    "secretmanager.secrets.getIamPolicy",
    "secretmanager.secrets.list",
    "secretmanager.versions.get",
    "secretmanager.versions.list",
    "compute.addresses.get",
    "compute.disks.get",
    "compute.firewalls.get",
    "compute.globalAddresses.get",
    "compute.instances.get",
    "compute.networks.get",
    "compute.projects.get",
    "compute.regions.get",
    "compute.routers.get",
    "compute.routes.get",
    "compute.subnetworks.get",
    "compute.zones.get",
    "dns.changes.get",
    "dns.managedZones.get",
    "dns.resourceRecordSets.get",
    "dns.resourceRecordSets.list",
    "run.jobs.get",
    "run.jobs.getIamPolicy",
    "run.services.get",
    "run.services.getIamPolicy",
    "pubsub.subscriptions.get",
    "pubsub.subscriptions.getIamPolicy",
    "pubsub.topics.get",
    "pubsub.topics.getIamPolicy",
    "cloudkms.cryptoKeys.get",
    "cloudkms.cryptoKeys.getIamPolicy",
    "cloudkms.keyRings.get",
    "artifactregistry.repositories.get",
    "artifactregistry.repositories.getIamPolicy",
    "logging.sinks.get",
    "logging.buckets.get",
    "monitoring.alertPolicies.get",
    "iam.workloadIdentityPools.get",
    "iam.workloadIdentityPoolProviders.get",
  ]

  # Secret containers, created once each; values are added outside Terraform.
  secret_ids = toset(flatten([for w in local.workspaces : values(w.third_party_credentials)]))

  # Assignments as model.Assignment, in the form internal/auth and internal/authz
  # expect (T097): GitHub repositories become github:<owner id>/<repository id>
  # cloud agents; service callers carry their quota, which the Plan API requires
  # (internal/authz/quota.go). Service callers are Google identities: this host
  # trusts no Entra issuer, so validation.tf refuses entra: principals.
  assignments = {
    for ws in keys(local.workspaces) : ws => concat(
      [for p in local.workspaces[ws].developers : {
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
        caller_type = "service"
        operations  = distinct(s.operations)
        quota       = { runs_per_hour = s.runs_per_hour, max_concurrent = s.max_concurrent }
      } if s.workspace == ws],
    )
  }
  # terraform_data.validation refuses malformed and duplicate principals with a
  # clear message; the workspace modules get only well-formed, first assignments
  # so that they don't add a second, less specific error.
  module_assignments = { for ws, as in local.assignments : ws => [
    for p in distinct([for a in as : a.principal if can(regex(local.principal_re, a.principal))]) : [for a in as : a if a.principal == p][0]
  ] }

  # What the CLI's local source check needs (login_config). egress_destinations is
  # enforced by the host only.
  login_catalog = {
    providers             = var.catalog.providers
    module_sources        = var.catalog.module_sources
    data_http_hosts       = var.catalog.data_http_hosts
    env_allowlist         = var.catalog.env_allowlist
    data_source_allowlist = var.catalog.data_source_allowlist
  }
}

# The extra_read_actions rule (FR-010, FR-012): an allowlist shared with the
# permission drift check. terraform_data.validation refuses what it refuses;
# the workspace modules get only the accepted permissions, so that their own
# check doesn't add a second error.
module "read_actions" {
  source = "../../modules/read-actions"
  host   = "gcp"
  actions = distinct(concat(local.base_read_permissions,
  flatten([for w in values(local.workspaces) : w.extra_read_actions])))
}

module "platform" {
  source = "../../modules/gcp-platform"

  project_id   = var.project_id
  region       = var.region
  name         = var.name
  profile      = var.profile
  labels       = local.labels
  images       = var.images
  image_mirror = var.image_mirror
  admins       = var.admins
  issuers      = local.issuers
  catalog      = local.platform_catalog
  # hardened.tf: the API's Direct VPC egress and the bucket's IP filter.
  hardened = !local.hardened ? null : {
    api_network_interface = module.hardened[0].api_network_interface
    storage_ip_filter = !var.hardened.restrict_platform_storage ? null : {
      vpc_ranges   = [module.hardened[0].api_cidr]
      public_cidrs = var.hardened.storage_allowed_cidrs
    }
  }
  rate_limits = {
    requests_per_minute                  = var.rate_limits.requests_per_minute
    max_concurrent_runs                  = var.rate_limits.max_concurrent_runs
    service_max_concurrent_per_workspace = var.rate_limits.service_max_concurrent_per_workspace
  }
  retention                            = var.retention
  exclude_api_request_logs             = var.exclude_api_request_logs
  allow_gcloud_sign_in                 = var.allow_gcloud_sign_in
  api_max_instances                    = var.api_max_instances
  deprivilege_default_service_accounts = var.deprivilege_default_service_accounts
  warm_workspaces                      = local.warm_workspaces
  # Hardened only: destroy can't remove the records, the platform bucket's
  # objects, or the audit log bucket until hardened.protect_audit_data is
  # turned off and applied. Minimal stays destroyable in one command.
  protect_audit_data = local.hardened && var.hardened.protect_audit_data
  # The adopter's policy archive (plan_policy_bundle.source = "archive"),
  # uploaded to the platform bucket; null keeps the policy in the runner image.
  plan_policy_archive = var.plan_policy_bundle.source == "archive" ? {
    path   = var.plan_policy_bundle.archive.path
    sha256 = var.plan_policy_bundle.archive.sha256
  } : null
}

resource "google_secret_manager_secret" "third_party" {
  for_each = local.secret_ids
  # module.platform.project_ready is the project ID once Secret Manager is
  # enabled. Never depends_on the whole module: the workspaces wait for these
  # secrets, and their create-before-destroy grants would then force
  # create-before-destroy on everything in module.platform, so a replaced plan
  # policy archive (one fixed object name) would be deleted right after its
  # replacement is written.
  project   = module.platform.project_ready
  secret_id = each.key
  labels    = local.labels
  replication {
    auto {}
  }
}

module "workspace" {
  source   = "../../modules/gcp-workspace"
  for_each = local.workspaces

  platform  = module.platform.workspace_inputs
  workspace = each.key
  # A prefix the root refuses (validation.tf, local.bad_locations) is not passed
  # on, as with extra_read_actions below, so the root's error is the one shown.
  state_locations = [for l in each.value.state_locations : l if
  (l.prefix == "" || endswith(l.prefix, "/")) && !startswith(l.prefix, "/") && !strcontains(l.prefix, "..")]
  read_scopes             = each.value.read_scopes
  base_read_permissions   = local.base_read_permissions
  extra_read_actions      = [for a in each.value.extra_read_actions : a if !contains(module.read_actions.refused, a)]
  third_party_credentials = each.value.third_party_credentials
  run_timeout_minutes     = each.value.run_timeout_minutes
  warm_runner             = each.value.warm_runner
  warm_runner_size        = try(each.value.warm_runner_size, {})
  plan_policy_blocking    = var.plan_policy_bundle.blocking
  plan_policy_archive     = module.platform.plan_policy_archive
  assignments             = local.module_assignments[each.key]
  azure_state = var.azure_state == null ? null : {
    tenant_id       = var.azure_state.tenant_id
    subscription_id = var.azure_state.subscription_id
    client_id       = lookup(var.azure_state.client_ids, each.key, null)
  }

  # The sample estate's bucket must exist before a workspace module reads it.
  # data.google_cloud_run_locations.warm (preflight.tf) checks the region for
  # warm runners first; it has no instance when none is on.
  depends_on = [google_secret_manager_secret.third_party, module.sample_estate, data.google_cloud_run_locations.warm]
}

# ---------------------------------------------------------------- sample estate

# The sample estate (contracts/deploy-variables.md, deploy_sample_estate): a
# state bucket shared by the workspaces payments-dev and network-prod, the
# stand-in apply identity that applies the units in examples/sample-estate/gcp,
# and the conformance suite's three test callers. The admins are developers of
# both workspaces, so they can plan the sample; the deployer may act as the
# apply identity and the test callers. Nothing in it is granted to a platform
# identity except, through the workspace modules, read access to each
# workspace's own prefix.
module "sample_estate" {
  source = "../../modules/sample-estate-gcp"
  count  = var.deploy_sample_estate ? 1 : 0

  # The project ID once the platform has prepared the project (its APIs). Not
  # depends_on = [module.platform]: the workspaces wait for this module (see
  # google_secret_manager_secret.third_party).
  project_id          = module.platform.project_ready
  region              = var.region
  name                = var.name
  labels              = local.labels
  developers          = var.admins
  apply_impersonators = local.sample_impersonators
  conformance         = true
  warm_runner         = var.sample_estate_warm_runner
}

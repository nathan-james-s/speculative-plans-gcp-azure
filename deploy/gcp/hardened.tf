# The hardened profile (profile = "hardened", spec US10): modules/gcp-hardened
# adds a name-based egress allowlist for runners and the Plan API, and, with
# hardened.restrict_platform_storage (off by default: it needs a role beyond
# Owner and has not run on a real deployment), limits the platform bucket to
# the platform's network. The profile also protects audit data from destroy
# (hardened.protect_audit_data, main.tf). On the minimal profile nothing here
# is created and the plan is unchanged (tests/hardened.tftest.hcl). Its checks
# are in validation.tf. See docs/spikes/gcp-hardened.md.

locals {
  hardened = var.profile == "hardened"

  # Azure state from this host (azure_state) needs Entra, the storage
  # accounts' blob endpoints, and Azure Resource Manager for refresh. On the
  # hardened profile those names are added to the runners' allowlist. On the
  # minimal profile runners reach Google APIs only, so validation.tf refuses
  # azure_state there (docs/decisions.md).
  # From var.workspaces only: the sample estate's workspaces have gcs state, and
  # reading them here would make the platform depend on the sample estate,
  # which depends on the platform.
  azure_accounts = distinct(flatten([for w in values(var.workspaces) : [
  for l in w.state_locations : l.account if l.backend == "azurerm" && l.account != ""]]))
  azure_destinations = length(local.azure_accounts) == 0 ? [] : concat(
    ["login.microsoftonline.com", "management.azure.com"],
    [for a in local.azure_accounts : "${a}.blob.core.windows.net"],
  )
  runner_destinations = sort(distinct(concat(var.catalog.egress_destinations, local.azure_destinations)))

  # The API's token issuers (discovery documents and signing keys). Google's
  # keys are on www.googleapis.com, reached through private.googleapis.com.
  api_destinations = sort(distinct([for i in local.issuers : regex("^https://([^/:]+)", i.issuer)[0]]))

  # What the runners and the API see in SPECPLAN_CATALOG: on the hardened
  # profile, egress_destinations is the effective runner allowlist.
  platform_catalog = local.hardened ? merge(var.catalog, { egress_destinations = local.runner_destinations }) : var.catalog

  egress_host_re = "^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$"
  bad_egress_destinations = [for h in var.catalog.egress_destinations : h if
    !can(regex(local.egress_host_re, h)) || can(regex("^[0-9.]+$", h)) ||
  endswith(h, ".googleapis.com") || h == "googleapis.com" || endswith(h, ".internal")]

  # Azure storage account names: 3-24 lowercase letters and digits.
  bad_azure_accounts = [for a in local.azure_accounts : a if !can(regex("^[a-z0-9]{3,24}$", a))]

  bad_storage_cidrs = [for c in var.hardened.storage_allowed_cidrs : c if
  !can(cidrhost(c, 0)) || startswith(c, "0.0.0.0/") || startswith(c, "::/")]

  # Owner does not include storage.buckets.setIpFilter or getIpFilter
  # (measured); roles/storage.admin does.
  deployer_is_storage_admin = anytrue([for b in jsondecode(data.google_project_iam_policy.this.policy_data).bindings :
    b.role == "roles/storage.admin" && try(b.condition, null) == null && anytrue([for m in b.members :
  m == "serviceAccount:${local.deployer_email}" || m == "user:${local.deployer_email}"])])
}

module "hardened" {
  source = "../../modules/gcp-hardened"
  count  = local.hardened ? 1 : 0

  project_id   = var.project_id
  region       = var.region
  zone         = var.hardened.proxy_zone
  name         = var.name
  labels       = local.labels
  network      = module.platform.network.id
  runner_tag   = module.platform.network.runner_tag
  runner_cidr  = module.platform.network.runner_cidr
  machine_type = var.hardened.proxy_machine_type
  # Only well-formed names: terraform_data.validation (validation.tf) refuses
  # the rest with a clearer message than the module's own check would.
  runner_destinations = [for h in local.runner_destinations : h if
  can(regex(local.egress_host_re, h)) && !can(regex("^[0-9.]+$", h))]
  api_destinations = local.api_destinations
}

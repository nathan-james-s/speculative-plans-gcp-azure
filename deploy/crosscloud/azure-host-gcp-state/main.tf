# GCP state for an Azure-hosted platform (spec US4, research.md R25,
# docs/spikes/azure-to-gcp.md). Applied in the GCP project that holds the
# workload identity pool and the plan service accounts, by someone with Owner
# there and the right to register an Entra application (the deployer of
# deploy/azure has both rights it needs: Application.ReadWrite.OwnedBy).
#
# The chain, with nothing stored anywhere:
#   1. A workspace's runner gets an Entra token for the audience application from
#      its managed identity. Assignment is required on that application, and
#      only the deployment's runner identities are assigned its runner role, so
#      no other identity in the tenant can get such a token (FR-057).
#   2. Google's STS accepts the token at the pool's provider, which trusts only
#      this tenant's v1 token issuer and this audience, and only tokens that
#      carry the runner role and the subject of a workspace managed identity.
#   3. The federated identity impersonates the workspace's read-only service
#      account. Each service account lets exactly one subject, its workspace's
#      managed identity, impersonate it.
#
# Every permission a GCP plan identity of an Azure-hosted deployment holds is
# granted in this file:
#   - roles/storage.objectViewer on its own gcs state locations: a managed folder
#     per prefix, or the bucket for an empty prefix. No object create, so no
#     state write and no lock (Principle I);
#   - a custom plan-reader role, with an explicit list of control-plane read
#     permissions, in each of its read scopes (never roles/viewer:
#     docs/spikes/gcp-readonly-plan.md).

locals {
  in     = var.crosscloud_inputs
  ws     = local.in.workspaces
  labels = merge(var.labels, { app = "specplan", "managed-by" = "terraform" })

  pool_name = "projects/${local.in.project_number}/locations/global/workloadIdentityPools/${local.in.pool_id}"
  # Entra's v1 token issuer for the tenant, exactly as it appears in the token's
  # iss claim, trailing slash included (docs/spikes/azure-to-gcp.md).
  issuer = "https://sts.windows.net/${local.in.tenant_id}/"

  locations = { for x in flatten([for ws, w in local.ws : [for l in w.state_locations : merge(l, { ws = ws })]]) :
  "${x.ws}|${x.bucket}/${x.prefix}" => x }
  folders = { for k, l in local.locations : k => l if l.prefix != "" }
  buckets = { for k, l in local.locations : k => l if l.prefix == "" }

  readers = { for x in flatten([for ws in keys(local.ws) : [for p in lookup(var.read_scopes, ws, []) : { ws = ws, project = p }]]) :
  "${x.ws}|${x.project}" => x }

  role_ids = { for ws in keys(local.ws) : ws => "${replace(local.in.name, "-", "_")}_xc_${replace(ws, "-", "_")}" }

  unknown_workspaces = setsubtract(concat(keys(var.read_scopes), keys(var.extra_read_actions)), keys(local.ws))
  # extra_read_actions go into the plan-reader role, which exists only in a
  # workspace's read scopes: with none they would grant nothing.
  actions_without_a_scope = sort([for ws, a in var.extra_read_actions : ws if length(a) > 0 && length(lookup(var.read_scopes, ws, [])) == 0])
}

# The same rule as the host roots and the permission drift check, applied to the
# whole plan-reader role (base and extra permissions).
module "read_actions" {
  source  = "../../../modules/read-actions"
  host    = "gcp"
  actions = distinct(concat(var.base_read_permissions, flatten(values(var.extra_read_actions))))
}

data "azuread_client_config" "current" {}

# Checks only: nothing is created.
resource "terraform_data" "checks" {
  lifecycle {
    precondition {
      condition     = data.azuread_client_config.current.tenant_id == local.in.tenant_id
      error_message = "The azuread provider signed in to another tenant than crosscloud_inputs.tenant_id: the audience application must be in the Azure host's tenant."
    }
    precondition {
      condition     = length(module.read_actions.refused) == 0
      error_message = "The plan-reader role may only hold ${module.read_actions.message}. Refused: ${join(", ", module.read_actions.refused)}."
    }
    precondition {
      condition     = length(local.unknown_workspaces) == 0
      error_message = "read_scopes and extra_read_actions may only name workspaces with gcs state in crosscloud_inputs: ${join(", ", local.unknown_workspaces)}."
    }
    precondition {
      condition     = length(local.actions_without_a_scope) == 0
      error_message = "extra_read_actions are granted only in the workspace's read_scopes, and these workspaces have none, so the actions would grant nothing: ${join(", ", local.actions_without_a_scope)}. Add read_scopes or remove extra_read_actions."
    }
  }
}

resource "google_project_service" "this" {
  for_each = toset(["iam.googleapis.com", "iamcredentials.googleapis.com", "sts.googleapis.com", "storage.googleapis.com"])
  project  = local.in.project_id
  service  = each.key
  # Other deployments in the project may use them.
  disable_on_destroy = false
}

# ---------------------------------------------------------------- Entra: the audience

resource "random_uuid" "runner_role" {}

# The audience of the Entra tokens Google accepts. No secret, certificate, or
# redirect: nothing signs in to it; runner identities only get tokens for it.
resource "azuread_application" "audience" {
  display_name     = "${local.in.name}-gcp-federation"
  owners           = [data.azuread_client_config.current.object_id]
  sign_in_audience = "AzureADMyOrg"
  identifier_uris  = [local.in.audience]
  tags             = [for k, v in local.labels : "${k}=${v}"]

  app_role {
    id                   = random_uuid.runner_role.result
    value                = "runner"
    display_name         = "Runner"
    description          = "A runner identity of the speculative plan platform: may get a token for GCP federation."
    allowed_member_types = ["Application"]
    enabled              = true
  }

  depends_on = [terraform_data.checks]
}

# Assignment required: Entra issues a token for the audience only to identities
# assigned a role on it.
resource "azuread_service_principal" "audience" {
  client_id                    = azuread_application.audience.client_id
  owners                       = [data.azuread_client_config.current.object_id]
  app_role_assignment_required = true
}

resource "azuread_app_role_assignment" "runner" {
  for_each            = local.ws
  app_role_id         = random_uuid.runner_role.result
  principal_object_id = each.value.principal_id
  resource_object_id  = azuread_service_principal.audience.object_id
}

# ---------------------------------------------------------------- GCP: the pool

resource "google_iam_workload_identity_pool" "entra" {
  project                   = local.in.project_id
  workload_identity_pool_id = local.in.pool_id
  display_name              = "${local.in.name} runners (Entra)"
  description               = "Runner identities of the Azure-hosted ${local.in.name} deployment."
  depends_on                = [google_project_service.this]
}

resource "google_iam_workload_identity_pool_provider" "entra" {
  project                            = local.in.project_id
  workload_identity_pool_id          = google_iam_workload_identity_pool.entra.workload_identity_pool_id
  workload_identity_pool_provider_id = local.in.provider_id
  display_name                       = "Entra runner identities"
  # The managed identity's object ID: sub and oid are equal in its app-only
  # tokens.
  attribute_mapping = {
    "google.subject" = "assertion.sub"
  }
  # Defence in depth beyond the issuer and audience: the token must carry the
  # audience application's runner role (only assigned identities get one) and
  # be from one of this deployment's runner identities.
  attribute_condition = "'runner' in assertion.roles && assertion.sub in [${join(", ", [for w in values(local.ws) : "'${w.principal_id}'"])}]"
  oidc {
    issuer_uri        = local.issuer
    allowed_audiences = [local.in.audience]
  }
}

# ---------------------------------------------------------------- per workspace

resource "google_service_account" "plan" {
  for_each     = local.ws
  project      = local.in.project_id
  account_id   = each.value.service_account_id
  display_name = "${local.in.name} plan identity (Azure host): ${each.key}"
  description  = "Read-only plan identity for workspace ${each.key} of the Azure-hosted ${local.in.name}. No key; only its managed identity may impersonate it."
  depends_on   = [terraform_data.checks]
}

# Exactly one subject may act as each service account: its workspace's managed
# identity (Principle IV).
resource "google_service_account_iam_member" "federation" {
  for_each           = local.ws
  service_account_id = google_service_account.plan[each.key].name
  role               = "roles/iam.workloadIdentityUser"
  member             = "principal://iam.googleapis.com/${local.pool_name}/subject/${each.value.principal_id}"
}

# State buckets must exist and use uniform bucket-level access: managed folders
# need it, and object ACLs could otherwise grant reads no folder shows.
data "google_storage_bucket" "state" {
  for_each = toset([for l in values(local.locations) : l.bucket])
  name     = each.key
  lifecycle {
    postcondition {
      condition     = self.uniform_bucket_level_access == true
      error_message = "State bucket ${each.key} must use uniform bucket-level access: plan identities are scoped to their prefixes with managed folders, which need it."
    }
  }
}

resource "google_storage_managed_folder" "state" {
  for_each = local.folders
  bucket   = each.value.bucket
  name     = each.value.prefix
  # Deleting a managed folder removes only its IAM policy; objects stay.
  force_destroy = true
  depends_on    = [data.google_storage_bucket.state]
}

resource "google_storage_managed_folder_iam_member" "state" {
  for_each       = local.folders
  bucket         = each.value.bucket
  managed_folder = google_storage_managed_folder.state[each.key].name
  role           = "roles/storage.objectViewer"
  member         = google_service_account.plan[each.value.ws].member
}

resource "google_storage_bucket_iam_member" "state" {
  for_each   = local.buckets
  bucket     = each.value.bucket
  role       = "roles/storage.objectViewer"
  member     = google_service_account.plan[each.value.ws].member
  depends_on = [data.google_storage_bucket.state]
}

resource "google_project_iam_custom_role" "reader" {
  for_each    = local.readers
  project     = each.value.project
  role_id     = local.role_ids[each.value.ws]
  title       = "${local.in.name} plan reader (Azure host): ${each.value.ws}"
  description = "Control-plane reads for refresh by workspace ${each.value.ws}. No object, document, or secret payload reads."
  permissions = distinct(concat(var.base_read_permissions, lookup(var.extra_read_actions, each.value.ws, [])))
  depends_on  = [terraform_data.checks]
}

resource "google_project_iam_member" "reader" {
  for_each = local.readers
  project  = each.value.project
  role     = google_project_iam_custom_role.reader[each.key].id
  member   = google_service_account.plan[each.value.ws].member
}

# IAM grants take a minute or two to apply everywhere.
resource "time_sleep" "grants" {
  create_duration = "${var.iam_propagation_seconds}s"
  triggers = {
    federation  = jsonencode([for m in google_service_account_iam_member.federation : m.id])
    assignments = jsonencode([for a in azuread_app_role_assignment.runner : a.id])
    state = jsonencode(concat(
      [for m in google_storage_managed_folder_iam_member.state : m.id],
      [for m in google_storage_bucket_iam_member.state : m.id],
    ))
    readers  = jsonencode([for m in google_project_iam_member.reader : m.id])
    provider = google_iam_workload_identity_pool_provider.entra.id
  }
}

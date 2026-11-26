# Preflight (T057): fail at plan time, naming what is missing, before anything is
# created. Everything here is a read the deployer needs anyway.
#
# - Reading the project and its IAM policy needs the Cloud Resource Manager API
#   and resourcemanager.projects.get / getIamPolicy; if either is missing the read
#   itself fails with the API or permission name.
# - Terraform enables the other APIs itself, which needs the Service Usage API.
# - Firestore, Cloud Run, and the rest need a linked billing account.
# - The deployer needs roles/owner on the project and nothing above it.

data "google_project" "this" {
  project_id = var.project_id
}

data "google_client_openid_userinfo" "deployer" {}

data "google_project_iam_policy" "this" {
  project = var.project_id
}

data "google_project_service" "required" {
  for_each = toset(["serviceusage.googleapis.com", "cloudresourcemanager.googleapis.com"])
  project  = var.project_id
  service  = each.key
}

locals {
  deployer_email = coalesce(data.google_client_openid_userinfo.deployer.email, "-")
  owners = flatten([for b in jsondecode(data.google_project_iam_policy.this.policy_data).bindings :
  b.members if b.role == "roles/owner" && try(b.condition, null) == null])
  deployer_is_owner = anytrue([for m in local.owners :
  m == "serviceAccount:${local.deployer_email}" || m == "user:${local.deployer_email}"])
  disabled_apis = [for s, d in data.google_project_service.required : s if d.id == null]
}

resource "terraform_data" "preflight" {
  lifecycle {
    precondition {
      condition     = length(local.disabled_apis) == 0
      error_message = "Required APIs are disabled in project ${var.project_id}: ${join(", ", local.disabled_apis)}. Enable them once (gcloud services enable ${join(" ", local.disabled_apis)} --project ${var.project_id}) and plan again; Terraform enables every other API itself."
    }
    precondition {
      condition     = try(data.google_project.this.billing_account, "") != ""
      error_message = "Project ${var.project_id} has no billing account linked, or the deployer can't see it (needs resourcemanager.projects.get and billing.resourcebillinginfo.get). Cloud Run and Firestore need billing."
    }
    precondition {
      condition     = var.preflight_owner_via_group || local.deployer_email == "-" || local.deployer_is_owner
      error_message = "The deployer ${local.deployer_email} does not hold roles/owner directly on project ${var.project_id} (missing right: roles/owner on the project; nothing above the project is needed). If it is granted through a group, set preflight_owner_via_group = true."
    }
  }
}

check "deployer_identity" {
  assert {
    condition     = local.deployer_email != "-"
    error_message = "Could not read the deployer's email (the credentials lack the userinfo.email scope), so the roles/owner preflight was skipped."
  }
}

# Warm runners are Cloud Run worker pools: the region must be a Cloud Run
# region of this project. Read only when some workspace has a warm runner, and
# after the platform has enabled the Cloud Run API (on a first apply the read,
# and so this check, happens during the apply, before any worker pool exists:
# the workspaces wait for it).
data "google_cloud_run_locations" "warm" {
  count = length(local.warm_workspaces) > 0 ? 1 : 0
  # The project ID, unknown until the platform has enabled its APIs, so a
  # first apply reads this after Cloud Run is on; not depends_on the whole
  # module (see google_secret_manager_secret.third_party in main.tf).
  project = module.platform.project_with_apis
  lifecycle {
    postcondition {
      condition     = contains(self.locations, var.region)
      error_message = "Warm runners (${join(", ", local.warm_workspaces)}) are Cloud Run worker pools, and Cloud Run is not available in ${var.region} for project ${var.project_id}. Choose a Cloud Run region, or turn warm_runner off."
    }
  }
}

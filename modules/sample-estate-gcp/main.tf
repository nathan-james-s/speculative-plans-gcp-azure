# The GCP sample estate (T054): a state bucket shared by two workspaces under
# different prefixes, a stand-in apply identity that plays the adopter's CI/CD,
# and, with conformance = true, the conformance suite's test callers. The units
# themselves are in examples/sample-estate/gcp; they are applied by the stand-in
# identity, never by the platform.
#
# Nothing here is granted to a platform identity. Each workspace's plan identity
# gets read access to its own prefix from modules/gcp-workspace (a managed
# folder), so the bucket is also the shared-bucket case of spec US5 scenario 3.

locals {
  labels = merge(var.labels, { app = "specplan", component = "sample-estate" })

  # The two workspaces and the prefixes the units in examples/sample-estate/gcp
  # write to (live/<workspace>/<unit> keeps its state under <workspace>/<unit>).
  # They are literals in the units' backend blocks, so they are fixed here too.
  prefixes = {
    payments-dev = "payments-dev/"
    network-prod = "network-prod/"
  }

  # The secret the runner loads into payments-dev/app's DB_PASSWORD. The module
  # creates no secret and no value: the platform root creates the container from
  # the workspace's third_party_credentials, and whoever applies the units adds
  # the value (the conformance suite adds a random one).
  planted_secret_id = "${var.name}-sample-db-password"

  # Test callers (conformance = true): caller is a developer of payments-dev;
  # other is a developer of both workspaces; unassigned is assigned nothing.
  test_callers = var.conformance ? toset(["caller", "other", "unassigned"]) : toset([])
  # Known at plan time (not read from the service accounts), because deploy/gcp
  # keys the workspaces' assignment documents by principal.
  caller_principal = { for k in local.test_callers : k => "google:${var.name}-cf-${k}@${var.project_id}.iam.gserviceaccount.com" }
  developers = {
    payments-dev = concat(var.developers, [for k in(var.conformance ? ["caller", "other"] : []) : local.caller_principal[k]])
    network-prod = concat(var.developers, [for k in(var.conformance ? ["other"] : []) : local.caller_principal[k]])
  }
}

resource "google_storage_bucket" "state" {
  project = var.project_id
  # Globally unique through the project ID, and known at plan time: deploy/gcp
  # keys each workspace's state grants by bucket and prefix.
  name                        = "${var.project_id}-${var.name}-sample-state"
  location                    = upper(var.region)
  storage_class               = "STANDARD"
  uniform_bucket_level_access = true
  public_access_prevention    = "enforced"
  # Sample data only: destroy removes the units' state with the bucket.
  force_destroy = true
  labels        = local.labels

  # Every write leaves a version, so a test can show that a plan wrote nothing.
  versioning {
    enabled = true
  }
  lifecycle_rule {
    condition {
      days_since_noncurrent_time = 30
    }
    action {
      type = "Delete"
    }
  }
  soft_delete_policy {
    retention_duration_seconds = 0
  }
}

# A new bucket lets every project viewer read its objects through the
# projectViewer convenience member. State holds secrets, so the legacy reader
# roles are made authoritative with only the apply identity in them
# (docs/spikes/gcp-readonly-plan.md). Project owners and editors keep their
# legacy owner roles.
resource "google_storage_bucket_iam_binding" "legacy_bucket_reader" {
  bucket  = google_storage_bucket.state.name
  role    = "roles/storage.legacyBucketReader"
  members = [google_service_account.apply.member]
}

resource "google_storage_bucket_iam_binding" "legacy_object_reader" {
  bucket  = google_storage_bucket.state.name
  role    = "roles/storage.legacyObjectReader"
  members = [google_service_account.apply.member]
}

# ---------------------------------------------------------------- stand-in apply identity

resource "google_service_account" "apply" {
  project      = var.project_id
  account_id   = "${var.name}-sample-apply"
  display_name = "${var.name} sample estate: stand-in apply identity"
  description  = "Plays the adopter's CI/CD: applies the sample units and writes their state. Never used by the platform. No key."
}

# Writes state and takes the state lock (a lock is an object create).
resource "google_storage_bucket_iam_member" "apply_state" {
  bucket = google_storage_bucket.state.name
  role   = "roles/storage.objectAdmin"
  member = google_service_account.apply.member
}

# The sample unit live/payments-dev/app creates one service account. The role
# is granted on the project, which also holds the platform's own service
# accounts (the API's and every plan identity), so it holds only what can't
# touch an existing account: create, and the reads a refresh needs. No delete,
# update, disable, IAM policy, or key permission. A condition on the account's
# name can't narrow delete instead: IAM conditions don't recognise resource
# attributes for service accounts. Destroying the sample unit therefore can't
# delete its account; the deployer deletes it (README).
resource "google_project_iam_custom_role" "apply" {
  project     = var.project_id
  role_id     = "${replace(var.name, "-", "_")}_sample_apply"
  title       = "${var.name} sample estate apply"
  description = "Lets the sample estate's stand-in apply identity create the sample unit's service account and read service accounts. It can't change or delete any."
  permissions = [
    "iam.serviceAccounts.create",
    "iam.serviceAccounts.get",
    "iam.serviceAccounts.list",
  ]
}

resource "google_project_iam_member" "apply" {
  project = var.project_id
  role    = google_project_iam_custom_role.apply.id
  member  = google_service_account.apply.member
}

resource "google_service_account_iam_member" "impersonate" {
  for_each           = toset(var.apply_impersonators)
  service_account_id = google_service_account.apply.name
  role               = "roles/iam.serviceAccountTokenCreator"
  member             = each.key
}

# ---------------------------------------------------------------- conformance test callers
#
# Three identities the conformance suite signs in to the Plan API as (with
# Google ID tokens) and attacks the cloud as. They hold no role anywhere and
# have no key; only apply_impersonators may obtain tokens for them.

resource "google_service_account" "test_caller" {
  for_each     = local.test_callers
  project      = var.project_id
  account_id   = "${var.name}-cf-${each.key}"
  display_name = "${var.name} conformance test caller: ${each.key}"
  description  = "Conformance suite test caller (${each.key}). No role, no key."
}

resource "google_service_account_iam_member" "impersonate_test_caller" {
  for_each           = { for p in setproduct(tolist(local.test_callers), var.apply_impersonators) : "${p[0]} ${p[1]}" => { caller = p[0], member = p[1] } }
  service_account_id = google_service_account.test_caller[each.value.caller].name
  role               = "roles/iam.serviceAccountTokenCreator"
  member             = each.value.member
}

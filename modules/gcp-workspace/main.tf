# One workspace: one read-only plan identity, one runner job, its state access,
# its platform-storage access, its secrets, and its records.
#
# Every permission a plan identity holds is granted in this file (contract
# deploy-variables.md, "Guarantees of the roots"). It holds:
#   - roles/storage.objectViewer on its own state locations: on a managed folder
#     per prefix, or on the whole bucket when the location's prefix is empty;
#   - a custom plan-reader role, with an explicit list of control-plane read
#     permissions, in each read scope (never roles/viewer:
#     docs/spikes/gcp-readonly-plan.md);
#   - a custom role with storage.objects.get only (read by name, no listing) on
#     the managed folder ws/<workspace>/ of the platform bucket, and
#     roles/storage.objectCreator on that bucket (a bucket grant, not a folder
#     grant) with a condition that admits only object names
#     ws/<workspace>/runs/<run>/out/..., where <run> is one path segment: any
#     run of its own workspace, not only the run it is executing
#     (docs/decisions.md);
#   - with a plan policy archive, the same storage.objects.get-only role on the
#     platform bucket for exactly the archive's object name;
#   - roles/secretmanager.secretAccessor on each of its own secrets;
#   - with warm_runner on, roles/pubsub.subscriber on its own warm subscription
#     (granted in warm.tf, the only other file that grants it anything).
# It holds no Firestore role and nothing on the job, the worker pool, or other
# prefixes.

locals {
  p    = var.platform
  ws   = var.workspace
  name = "${local.p.name}-ws-${local.ws}"
  # Service account IDs are 6-30 characters. Long names keep a readable start
  # and a hash so they stay unique.
  sa_id = length(local.name) <= 30 ? local.name : format("%s-ws-%s-%s",
  substr(local.p.name, 0, 8), substr(local.ws, 0, 12), substr(sha1(local.ws), 0, 5))
  role_id        = "${replace(local.p.name, "-", "_")}_rd_${replace(local.ws, "-", "_")}"
  runner_role_id = "${replace(local.p.name, "-", "_")}_rn_${replace(local.ws, "-", "_")}"

  gcs_locations = [for l in var.state_locations : l if l.backend == "gcs"]
  # A prefix that is neither empty nor ends in "/" is refused (variables.tf);
  # the filter keeps this module from granting anything for one regardless.
  state_folders = { for l in local.gcs_locations : "${l.bucket}/${l.prefix}" => l if endswith(l.prefix, "/") }
  state_buckets = toset([for l in local.gcs_locations : l.bucket if l.prefix == ""])
  # The platform bucket holds every workspace's run inputs and output and every
  # upload: read access to any prefix of it as "state" would cross workspaces.
  # deploy/gcp refuses it by name pattern at plan time; this is the check by
  # the bucket's real name (known at apply on a first deployment).
  platform_bucket_error = "Workspace ${local.ws}: a state location can't be in the platform's own bucket (${local.p.bucket}): its runner would read other runs' inputs and output. Keep state in a bucket of its own."

  runner_prefix = "ws/${local.ws}/"
  runs_object   = "projects/_/buckets/${local.p.bucket}/objects/ws/${local.ws}/runs/"

  run_timeout_seconds = var.run_timeout_minutes * 60
  # The job's own limit is a backstop; the runner and the API enforce the run
  # time limit, because an execution override can change the job timeout
  # (docs/spikes/gcp-job-exec.md).
  job_timeout_seconds = local.run_timeout_seconds + 300
}

# The read-only rule for the plan-reader role (modules/read-actions), checked
# here because this module grants it: deploy/gcp refuses the same permissions
# with the same rule. It covers the base list too.
module "read_actions" {
  source  = "../read-actions"
  host    = "gcp"
  actions = distinct(concat(var.base_read_permissions, var.extra_read_actions))
}

resource "google_service_account" "runner" {
  project      = local.p.project_id
  account_id   = local.sa_id
  display_name = "${local.p.name} plan identity: ${local.ws}"
  description  = "Read-only plan identity and runner for workspace ${local.ws}. No key."

  lifecycle {
    precondition {
      condition     = length(module.read_actions.refused) == 0
      error_message = "Workspace ${local.ws}: the plan-reader role may only hold ${module.read_actions.message}. Refused: ${join(", ", module.read_actions.refused)}."
    }
  }
}

# ---------------------------------------------------------------- state (read only)
#
# Shared buckets (spec US5 scenario 3): several workspaces may keep state under
# different prefixes of one bucket. Each gets roles/storage.objectViewer on a
# managed folder named after its own prefix and nothing on the bucket, so its
# identity can read and list only inside that prefix. The root rejects
# overlapping prefixes (deploy/gcp/validation.tf); this module checks at plan
# time what only a read of the bucket can show.

# Every gcs state bucket must exist and use uniform bucket-level access. Managed
# folders need it, and with fine-grained ACLs an object ACL could grant read
# access that no managed folder or bucket policy shows.
data "google_storage_bucket" "state" {
  for_each = toset([for l in local.gcs_locations : l.bucket])
  name     = each.key
  lifecycle {
    postcondition {
      condition     = self.uniform_bucket_level_access == true
      error_message = "State bucket ${each.key} must use uniform bucket-level access: workspace ${local.ws} is scoped to its prefixes with managed folders, which need it, and object ACLs could grant reads outside them. Enable it on the bucket (it can't be turned off again after 90 days) and plan again."
    }
  }
}

resource "google_storage_managed_folder" "state" {
  for_each = local.state_folders
  bucket   = each.value.bucket
  name     = each.value.prefix
  # Deleting a managed folder removes only its IAM policy; objects stay.
  force_destroy = true
  depends_on    = [data.google_storage_bucket.state]

  lifecycle {
    precondition {
      condition     = each.value.bucket != local.p.bucket
      error_message = local.platform_bucket_error
    }
  }
}

resource "google_storage_managed_folder_iam_member" "state" {
  for_each       = local.state_folders
  bucket         = each.value.bucket
  managed_folder = google_storage_managed_folder.state[each.key].name
  role           = "roles/storage.objectViewer"
  member         = google_service_account.runner.member
}

resource "google_storage_bucket_iam_member" "state" {
  for_each = local.state_buckets
  bucket   = each.key
  role     = "roles/storage.objectViewer"
  member   = google_service_account.runner.member

  lifecycle {
    precondition {
      condition     = each.key != local.p.bucket
      error_message = local.platform_bucket_error
    }
  }
}

# ---------------------------------------------------------------- read scopes

resource "google_project_iam_custom_role" "reader" {
  for_each    = toset(var.read_scopes)
  project     = each.key
  role_id     = local.role_id
  title       = "${local.p.name} plan reader: ${local.ws}"
  description = "Control-plane reads for refresh by workspace ${local.ws}. No object, document, or secret payload reads."
  permissions = distinct(concat(var.base_read_permissions, var.extra_read_actions))
}

resource "google_project_iam_member" "reader" {
  for_each = toset(var.read_scopes)
  project  = each.key
  role     = google_project_iam_custom_role.reader[each.key].id
  member   = google_service_account.runner.member
}

# ---------------------------------------------------------------- platform storage

resource "google_storage_managed_folder" "runner" {
  bucket        = local.p.bucket
  name          = local.runner_prefix
  force_destroy = true
}

# Read, never list: a runner reads its own run's request and bundle by name, and
# listing would show it every other run of the workspace (FR-049).
resource "google_project_iam_custom_role" "runner_read" {
  project     = local.p.project_id
  role_id     = local.runner_role_id
  title       = "${local.p.name} runner input reader: ${local.ws}"
  description = "Reads objects by name in ws/${local.ws}/ of the platform bucket, where it is granted. No listing."
  permissions = ["storage.objects.get"]
}

# Cloud Storage refuses a custom role it can't see yet ("does not exist in the
# resource's hierarchy"): a new role took 18 seconds to be usable on a managed
# folder (docs/validation-gcp.md).
resource "time_sleep" "runner_role" {
  create_duration = "60s"
  triggers        = { role = google_project_iam_custom_role.runner_read.id }
}

resource "google_storage_managed_folder_iam_member" "runner_read" {
  bucket         = local.p.bucket
  managed_folder = google_storage_managed_folder.runner.name
  role           = time_sleep.runner_role.triggers.role
  member         = google_service_account.runner.member
  # A replaced grant never leaves the runner without its read.
  lifecycle {
    create_before_destroy = true
  }
}

# Create, never replace or delete (replacing needs storage.objects.delete), and
# only output names: the runner can't plant a request or bundle for a run. The
# grant is on the bucket, with a condition, because one role on the workspace's
# managed folder could not tell out/ from the run's inputs.
#
# The condition admits exactly the names
#   ws/<workspace>/runs/<run>/out/<anything>
# where <run> is one non-empty path segment. IAM conditions have no regex
# match; resource.name supports startsWith, endsWith and extract, and
# extract("<prefix>{x}<suffix>") returns the text between the first <prefix>
# and the first <suffix> after it, or "" when either is missing
# (https://cloud.google.com/iam/docs/conditions-attribute-reference). So:
#   - startsWith anchors the bucket, the workspace and runs/ at the start;
#   - extract("...runs/{run}/out/") != "" requires a "/out/" somewhere after a
#     non-empty start;
#   - extract("...runs/{run}/out/") == extract("...runs/{run}/") requires that
#     "/out/" to come straight after the first segment. Without it, the text
#     before "/out/" could span segments, and a name such as
#     ws/<workspace>/runs/<run>/x/out/y would be admitted.
# What the condition cannot say is which run: a runner may create output names
# under any run of its own workspace (docs/decisions.md).
resource "google_storage_bucket_iam_member" "runner_create_output" {
  bucket = local.p.bucket
  role   = "roles/storage.objectCreator"
  member = google_service_account.runner.member
  condition {
    title       = "${local.ws}-output-chunks-only"
    description = "Create output chunks of this workspace's runs only."
    expression  = "resource.name.startsWith(\"${local.runs_object}\") && resource.name.extract(\"${local.runs_object}{run}/out/\") != \"\" && resource.name.extract(\"${local.runs_object}{run}/out/\") == resource.name.extract(\"${local.runs_object}{run}/\")"
  }
}

# The adopter's plan policy archive, when the deployment has one
# (plan_policy_bundle.source = "archive"): the same storage.objects.get-only
# role, on the bucket, with a condition naming exactly that object. No list
# (the role has no storage.objects.list), no create, no delete. The runner
# checks the archive's SHA-256 before using it.
resource "google_storage_bucket_iam_member" "runner_policy_archive" {
  count  = var.plan_policy_archive == null ? 0 : 1
  bucket = local.p.bucket
  role   = time_sleep.runner_role.triggers.role
  member = google_service_account.runner.member
  condition {
    title       = "${local.ws}-plan-policy-archive-only"
    description = "Read the plan policy archive by name, and nothing else."
    expression  = "resource.name == \"projects/_/buckets/${local.p.bucket}/objects/${var.plan_policy_archive.key}\""
  }
}

# ---------------------------------------------------------------- secrets

resource "google_secret_manager_secret_iam_member" "runner" {
  for_each  = toset(values(var.third_party_credentials))
  project   = local.p.project_id
  secret_id = each.key
  role      = "roles/secretmanager.secretAccessor"
  member    = google_service_account.runner.member
}

# ---------------------------------------------------------------- runner job

locals {
  # The job's size, and the runner's environment, which the job shares with
  # the warm runner's worker pool (warm.tf). The order of the environment is
  # the job's own. The job is billed only while it runs, so it keeps room for
  # large plans; the warm instance is billed all month and has its own,
  # smaller default (var.warm_runner_size).
  runner_limits = {
    cpu    = "2"
    memory = "4Gi"
  }
  warm_limits = {
    cpu    = var.warm_runner_size.cpu
    memory = var.warm_runner_size.memory
  }
  warm_memory_gib = (endswith(local.warm_limits.memory, "Gi") ? 1 : 1 / 1024) * tonumber(trimsuffix(trimsuffix(local.warm_limits.memory, "Gi"), "Mi"))
  runner_env = concat(
    [
      { name = "SPECPLAN_HOST", value = "gcp" },
      { name = "SPECPLAN_PROFILE", value = local.p.profile },
      { name = "SPECPLAN_WORKSPACE", value = local.ws },
      # A runner gets no record store and no dispatcher (FR-049).
      { name = "SPECPLAN_STORES", value = jsonencode({ blobs = local.p.bucket, secrets = local.p.secrets_parent }) },
      { name = "SPECPLAN_CATALOG", value = jsonencode(local.p.catalog) },
      # internal/runner LoadSettings reads these four; the first is required.
      { name = "SPECPLAN_STATE_LOCATIONS", value = jsonencode(local.record_locations) },
      { name = "SPECPLAN_THIRD_PARTY_CREDENTIALS", value = jsonencode(var.third_party_credentials) },
      { name = "SPECPLAN_RUN_TIMEOUT", value = "${var.run_timeout_minutes}m" },
      { name = "SPECPLAN_PLAN_POLICY_BLOCKING", value = tostring(var.plan_policy_blocking) },
    ],
    # The adopter's policy archive (runner_policy_archive): where it is and its
    # SHA-256. Without one, the runner evaluates the policy in its image.
    var.plan_policy_archive == null ? [] : [
      { name = "SPECPLAN_PLAN_POLICY_ARCHIVE", value = var.plan_policy_archive.key },
      { name = "SPECPLAN_PLAN_POLICY_ARCHIVE_SHA256", value = var.plan_policy_archive.sha256 },
    ],
    # Azure state (azure_state.tf): names only, no credential.
    local.azure_federation == null ? [] : [{ name = "SPECPLAN_AZURE_FEDERATION", value = jsonencode(local.azure_federation) }],
    # With the warm runner on, the job and the warm instance claim every run
    # before reading it (contracts/runner.md, "Warm mode").
    var.warm_runner ? [{ name = "SPECPLAN_RUN_CLAIM", value = "true" }] : [],
  )
}

resource "google_cloud_run_v2_job" "runner" {
  project             = local.p.project_id
  name                = local.name
  location            = local.p.region
  deletion_protection = false
  labels              = merge(local.p.labels, { workspace = local.ws })

  template {
    task_count = 1
    labels     = merge(local.p.labels, { workspace = local.ws })
    template {
      service_account = google_service_account.runner.email
      max_retries     = 0
      timeout         = "${local.job_timeout_seconds}s"

      vpc_access {
        egress = "ALL_TRAFFIC"
        network_interfaces {
          network    = local.p.network
          subnetwork = local.p.subnetwork
          tags       = [local.p.runner_tag]
        }
      }

      containers {
        image = local.p.runner_image
        resources {
          limits = local.runner_limits
        }
        # The runner's environment (local.runner_env), in its order.
        dynamic "env" {
          for_each = local.runner_env
          content {
            name  = env.value.name
            value = env.value.value
          }
        }
      }
    }
  }

  depends_on = [
    google_storage_managed_folder_iam_member.runner_read,
    google_storage_bucket_iam_member.runner_create_output,
    google_storage_bucket_iam_member.runner_policy_archive,
  ]
}

# The API may start this job with overrides and do nothing else to it
# (docs/spikes/gcp-job-exec.md).
resource "google_cloud_run_v2_job_iam_member" "api_executes" {
  project  = local.p.project_id
  location = local.p.region
  name     = google_cloud_run_v2_job.runner.name
  role     = "roles/run.jobsExecutorWithOverrides"
  member   = local.p.api_member
}

# IAM grants take a minute or two to apply everywhere. Without this wait, a run
# started right after a fresh apply could fail to start (the API's right to run
# the job) or to read its inputs and state (the runner's grants). The apply ends
# after it; replacing a grant replaces the wait.
resource "time_sleep" "grants" {
  create_duration = "${var.iam_propagation_seconds}s"
  # The warm runner's two grants (warm.tf) are added only when it is on, so a
  # workspace without it keeps exactly its triggers.
  triggers = merge({
    api_executes  = google_cloud_run_v2_job_iam_member.api_executes.id
    runner_read   = google_storage_managed_folder_iam_member.runner_read.id
    runner_create = google_storage_bucket_iam_member.runner_create_output.id
    state = jsonencode(concat(
      [for m in google_storage_managed_folder_iam_member.state : m.id],
      [for m in google_storage_bucket_iam_member.state : m.id],
    ))
    readers = jsonencode([for m in google_project_iam_member.reader : m.id])
    secrets = jsonencode([for m in google_secret_manager_secret_iam_member.runner : m.id])
    }, !var.warm_runner ? {} : {
    warm_publish   = google_pubsub_topic_iam_member.api_publishes[0].id
    warm_subscribe = google_pubsub_subscription_iam_member.runner_subscribes[0].id
    }, var.plan_policy_archive == null ? {} : {
    policy_archive = google_storage_bucket_iam_member.runner_policy_archive[0].id
  })
}

# ---------------------------------------------------------------- records

locals {
  # model.StateLocation, for the workspace record and the runner's environment.
  record_locations = [for l in var.state_locations :
    l.backend == "gcs"
    ? { cloud = "gcp", backend = "gcs", bucket = l.bucket, prefix = l.prefix, workspace = local.ws }
    : { cloud = "azure", backend = "azurerm", account = l.account, container = l.container, prefix = l.prefix, workspace = local.ws }
  ]
  record = {
    name                    = local.ws
    state_locations         = local.record_locations
    runner_ref              = google_cloud_run_v2_job.runner.id
    identity_ref            = google_service_account.runner.email
    third_party_credentials = var.third_party_credentials
    extra_read_actions      = var.extra_read_actions
    # time.Duration encodes as nanoseconds.
    run_timeout = local.run_timeout_seconds * 1000000000
  }
  # Assignment keys are authz.AssignmentKey: "<PrincipalKey(principal)>~<workspace>".
  # PrincipalKey writes every byte outside [a-z0-9.@_-] as %XX. var.assignments
  # admits only ':', '/', and '+' beyond that set, so these three replacements
  # are the whole escape.
  principal_keys = { for a in var.assignments : a.principal =>
    replace(replace(replace(a.principal, ":", "%3A"), "/", "%2F"), "+", "%2B")
  }
  # Record keys become Firestore document IDs by the rule in internal/cloud/gcp
  # EncodeDocID: a plain key is its own ID, anything else is "~" plus unpadded
  # base64url. Assignment keys hold "%" and "~", so they always take the second
  # form. (A "%2F" escape as the ID itself does not survive: the provider sends
  # the ID in a REST path and the server decodes it.)
  assignments = { for a in var.assignments : "${local.principal_keys[a.principal]}~${local.ws}" => merge(
    { principal = a.principal, caller_type = a.caller_type, workspace = local.ws, operations = a.operations },
    a.quota == null ? {} : { quota = a.quota },
  ) }
}

resource "google_firestore_document" "workspace" {
  project     = local.p.project_id
  database    = local.p.database
  collection  = "workspaces"
  document_id = local.ws
  fields = jsonencode({
    key  = { stringValue = local.ws }
    data = { bytesValue = base64encode(jsonencode(local.record)) }
    rev  = { integerValue = "0" }
  })
}

resource "google_firestore_document" "assignment" {
  for_each   = local.assignments
  project    = local.p.project_id
  database   = local.p.database
  collection = "assignments"
  document_id = (can(regex("^[A-Za-z0-9][A-Za-z0-9_.@:+-]*$", each.key)) ? each.key
  : "~${join("_", split("/", replace(replace(base64encode(each.key), "+", "-"), "=", "")))}")
  fields = jsonencode({
    key  = { stringValue = each.key }
    data = { bytesValue = base64encode(jsonencode(each.value)) }
    rev  = { integerValue = "0" }
  })
}

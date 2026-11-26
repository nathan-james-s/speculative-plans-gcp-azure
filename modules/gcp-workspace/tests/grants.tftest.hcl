# The complete set of grants this module makes, offline with mocked providers.
#
# The module's promise is that a plan identity holds what main.tf's header
# lists and nothing else: read-only state, the plan-reader role, read by name
# and create-only output in its own part of the platform bucket, its own
# secrets, its own warm subscription, and no Firestore role at all. The other
# test files pin single grants. This one closes the set, in two steps:
#
#   1. It reads the module's own .tf files and compares every resource whose
#      type grants access (IAM members, bindings, policies, custom roles, ACLs)
#      and every module call with the list below. A grant added in a new
#      resource or through a new module fails here until it is listed, and so
#      reviewed.
#   2. With every optional grant switched on, it pins the role, the resource,
#      the member, and the condition of each listed resource, so widening one
#      of them fails too.
#
# Run with `tofu test` or `terraform test`.

mock_provider "google" {
  mock_resource "google_service_account" {
    defaults = {
      email  = "sa-a@example-project.iam.gserviceaccount.com"
      member = "serviceAccount:sa-a@example-project.iam.gserviceaccount.com"
    }
  }
  mock_resource "google_cloud_run_v2_job" {
    defaults = {
      id = "projects/example-project/locations/us-central1/jobs/specplan-ws-ws-a"
    }
  }
  mock_resource "google_pubsub_topic" {
    defaults = {
      id = "projects/example-project/topics/specplan-ws-ws-a-warm"
    }
  }
  mock_resource "google_pubsub_subscription" {
    defaults = {
      id = "projects/example-project/subscriptions/specplan-ws-ws-a-warm"
    }
  }
  mock_resource "google_cloud_run_v2_worker_pool" {
    defaults = {
      id = "projects/example-project/locations/us-central1/workerPools/specplan-wp-ws-a"
    }
  }
  mock_data "google_storage_bucket" {
    defaults = { uniform_bucket_level_access = true }
  }
}

mock_provider "time" {}

variables {
  platform = {
    project_id     = "example-project"
    region         = "us-central1"
    name           = "specplan"
    profile        = "minimal"
    labels         = { app = "specplan" }
    runner_image   = "example.invalid/runner:test"
    catalog        = { providers = [], module_sources = [], data_http_hosts = [], env_allowlist = [], egress_destinations = [] }
    bucket         = "platform-bucket"
    database       = "specplan"
    network        = "projects/example-project/global/networks/runner"
    subnetwork     = "projects/example-project/regions/us-central1/subnetworks/runner"
    runner_tag     = "specplan-runner"
    api_member     = "serviceAccount:api@example-project.iam.gserviceaccount.com"
    secrets_parent = "projects/example-project"
  }
  workspace             = "ws-a"
  base_read_permissions = ["compute.instances.get"]
  extra_read_actions    = ["cloudsql.instances.get"]
  read_scopes           = ["example-project", "workload-project"]
  # Every kind of state location: a prefix of a shared bucket, and a whole bucket.
  state_locations = [
    { backend = "gcs", bucket = "shared-state", prefix = "team-a/" },
    { backend = "gcs", bucket = "ws-a-only", prefix = "" },
  ]
  third_party_credentials = { DATADOG_API_KEY = "ws-a-datadog" }
  # Every optional grant on.
  warm_runner = true
  plan_policy_archive = {
    key    = "policy/plan-policy.tar.gz"
    sha256 = "7ba6a722093c3c75447d647452bd0a601461a84ded7ef94534b8c9a3c0ffa812"
  }
}

# Step 1: nothing grants access but the resources listed here.
run "the_module_declares_these_grants_and_no_others" {
  command = plan

  assert {
    condition = toset(flatten([for f in fileset(path.module, "*.tf") : [
      for m in regexall("(?m)^\\s*resource\\s+\"([^\"]+)\"\\s+\"([^\"]+)\"", file("${path.module}/${f}")) :
      "${m[0]}.${m[1]}" if can(regex("iam|acl|access_control", m[0]))
      ]])) == toset([
      # The plan identity (the runner's service account).
      "google_storage_managed_folder_iam_member.state",
      "google_storage_bucket_iam_member.state",
      "google_project_iam_custom_role.reader",
      "google_project_iam_member.reader",
      "google_project_iam_custom_role.runner_read",
      "google_storage_managed_folder_iam_member.runner_read",
      "google_storage_bucket_iam_member.runner_create_output",
      "google_storage_bucket_iam_member.runner_policy_archive",
      "google_secret_manager_secret_iam_member.runner",
      "google_pubsub_subscription_iam_member.runner_subscribes",
      # The Plan API, on this workspace's job and warm topic only.
      "google_cloud_run_v2_job_iam_member.api_executes",
      "google_pubsub_topic_iam_member.api_publishes",
    ])
    error_message = "modules/gcp-workspace declares a resource that grants access (an IAM member, binding, policy, custom role, or ACL) that this test does not list, or one listed here is gone. A plan identity holds exactly the listed grants: no Firestore or Datastore role, and nothing that writes state. If the new grant is intended, add it here and pin its role, resource, member, and condition in the run below. Declared: ${join(", ", sort(flatten([for f in fileset(path.module, "*.tf") : [for m in regexall("(?m)^\\s*resource\\s+\"([^\"]+)\"\\s+\"([^\"]+)\"", file("${path.module}/${f}")) : "${m[0]}.${m[1]}" if can(regex("iam|acl|access_control", m[0]))]])))}"
  }
  # A grant could also arrive through a module call or a JSON configuration
  # file, which the scan above does not read.
  assert {
    condition = toset(flatten([for f in fileset(path.module, "*.tf") :
    [for m in regexall("(?m)^\\s*module\\s+\"([^\"]+)\"", file("${path.module}/${f}")) : m[0]]])) == toset(["read_actions"])
    error_message = "modules/gcp-workspace calls a module this test does not list. read_actions (modules/read-actions) creates nothing; any other module could grant the plan identity something this test cannot see."
  }
  assert {
    condition     = length(fileset(path.module, "*.tf.json")) == 0
    error_message = "modules/gcp-workspace has a .tf.json file, which the scan of resources that grant access does not read."
  }
}

# Step 2: each of those grants, exactly.
run "every_grant_is_pinned" {
  command = apply

  # --- State: Object Viewer, on the prefix's managed folder or the whole bucket.
  assert {
    condition     = keys(google_storage_managed_folder_iam_member.state) == ["shared-state/team-a/"] && keys(google_storage_bucket_iam_member.state) == ["ws-a-only"]
    error_message = "one state grant per location: the managed folder of a prefix, the bucket of an empty prefix"
  }
  assert {
    condition = alltrue([for m in google_storage_managed_folder_iam_member.state :
      m.role == "roles/storage.objectViewer" && m.bucket == "shared-state" && m.managed_folder == "team-a/" &&
    m.member == google_service_account.runner.member && length(m.condition) == 0])
    error_message = "state under a prefix: exactly roles/storage.objectViewer, on that prefix's managed folder, for the plan identity. Any role that writes would allow a state write or a lock."
  }
  assert {
    condition = alltrue([for m in google_storage_bucket_iam_member.state :
      m.role == "roles/storage.objectViewer" && m.bucket == "ws-a-only" &&
    m.member == google_service_account.runner.member && length(m.condition) == 0])
    error_message = "state in a whole bucket: exactly roles/storage.objectViewer on that bucket, for the plan identity. Any role that writes would allow a state write or a lock."
  }

  # --- Read scopes: the custom plan-reader role, in each read scope and nowhere else.
  assert {
    condition = (toset(keys(google_project_iam_custom_role.reader)) == toset(["example-project", "workload-project"]) &&
      alltrue([for k, r in google_project_iam_custom_role.reader :
    r.project == k && r.role_id == "specplan_rd_ws_a" && r.permissions == toset(["compute.instances.get", "cloudsql.instances.get"])]))
    error_message = "the plan-reader role holds the base permissions and the admin's extra reads, and nothing else"
  }
  assert {
    condition = (toset(keys(google_project_iam_member.reader)) == toset(["example-project", "workload-project"]) &&
      alltrue([for k, m in google_project_iam_member.reader :
        m.project == k && m.role == google_project_iam_custom_role.reader[k].id &&
    m.member == google_service_account.runner.member && length(m.condition) == 0]))
    error_message = "the only project role the plan identity holds is its own plan-reader role, in its read scopes: no predefined role (so no Firestore, Datastore, or Viewer role)"
  }

  # --- Platform bucket: read by name in its own folder, create output only.
  assert {
    condition     = google_project_iam_custom_role.runner_read.permissions == toset(["storage.objects.get"]) && google_project_iam_custom_role.runner_read.project == "example-project"
    error_message = "the runner's input role holds exactly storage.objects.get: no list, create, or delete"
  }
  assert {
    condition = (google_storage_managed_folder_iam_member.runner_read.bucket == "platform-bucket" &&
      google_storage_managed_folder_iam_member.runner_read.managed_folder == "ws/ws-a/" &&
      google_storage_managed_folder_iam_member.runner_read.role == google_project_iam_custom_role.runner_read.id &&
      google_storage_managed_folder_iam_member.runner_read.member == google_service_account.runner.member &&
    length(google_storage_managed_folder_iam_member.runner_read.condition) == 0)
    error_message = "the get-only role, on ws/ws-a/ of the platform bucket, for the plan identity"
  }
  assert {
    condition = (google_storage_bucket_iam_member.runner_create_output.bucket == "platform-bucket" &&
      google_storage_bucket_iam_member.runner_create_output.role == "roles/storage.objectCreator" &&
      google_storage_bucket_iam_member.runner_create_output.member == google_service_account.runner.member &&
      one(google_storage_bucket_iam_member.runner_create_output.condition).expression ==
    "resource.name.startsWith(\"projects/_/buckets/platform-bucket/objects/ws/ws-a/runs/\") && resource.name.extract(\"projects/_/buckets/platform-bucket/objects/ws/ws-a/runs/{run}/out/\") != \"\" && resource.name.extract(\"projects/_/buckets/platform-bucket/objects/ws/ws-a/runs/{run}/out/\") == resource.name.extract(\"projects/_/buckets/platform-bucket/objects/ws/ws-a/runs/{run}/\")")
    error_message = "roles/storage.objectCreator on the platform bucket, only with the whole condition: names ws/ws-a/runs/<one segment>/out/... Got: ${one(google_storage_bucket_iam_member.runner_create_output.condition).expression}"
  }
  assert {
    condition = (length(google_storage_bucket_iam_member.runner_policy_archive) == 1 &&
      google_storage_bucket_iam_member.runner_policy_archive[0].bucket == "platform-bucket" &&
      google_storage_bucket_iam_member.runner_policy_archive[0].role == google_project_iam_custom_role.runner_read.id &&
      google_storage_bucket_iam_member.runner_policy_archive[0].member == google_service_account.runner.member &&
      one(google_storage_bucket_iam_member.runner_policy_archive[0].condition).expression ==
    "resource.name == \"projects/_/buckets/platform-bucket/objects/policy/plan-policy.tar.gz\"")
    error_message = "the get-only role on the platform bucket, only for the policy archive's exact object name"
  }

  # --- Secrets: each of its own, never the project.
  assert {
    condition = (keys(google_secret_manager_secret_iam_member.runner) == ["ws-a-datadog"] &&
      alltrue([for k, m in google_secret_manager_secret_iam_member.runner :
        m.role == "roles/secretmanager.secretAccessor" && m.secret_id == k && m.project == "example-project" &&
    m.member == google_service_account.runner.member && length(m.condition) == 0]))
    error_message = "secretAccessor on each secret the workspace maps, and no other"
  }

  # --- Warm runner: the plan identity pulls its own subscription; the API
  # publishes to this workspace's topic. Nothing else.
  assert {
    condition = (length(google_pubsub_subscription_iam_member.runner_subscribes) == 1 &&
      google_pubsub_subscription_iam_member.runner_subscribes[0].role == "roles/pubsub.subscriber" &&
      google_pubsub_subscription_iam_member.runner_subscribes[0].subscription == "specplan-ws-ws-a-warm" &&
      google_pubsub_subscription_iam_member.runner_subscribes[0].project == "example-project" &&
      google_pubsub_subscription_iam_member.runner_subscribes[0].member == google_service_account.runner.member &&
    length(google_pubsub_subscription_iam_member.runner_subscribes[0].condition) == 0)
    error_message = "the plan identity holds roles/pubsub.subscriber on its own warm subscription only"
  }
  assert {
    condition = (length(google_pubsub_topic_iam_member.api_publishes) == 1 &&
      google_pubsub_topic_iam_member.api_publishes[0].role == "roles/pubsub.publisher" &&
      google_pubsub_topic_iam_member.api_publishes[0].topic == "specplan-ws-ws-a-warm" &&
      google_pubsub_topic_iam_member.api_publishes[0].project == "example-project" &&
      google_pubsub_topic_iam_member.api_publishes[0].member == "serviceAccount:api@example-project.iam.gserviceaccount.com" &&
    length(google_pubsub_topic_iam_member.api_publishes[0].condition) == 0)
    error_message = "the API, and not the plan identity, holds roles/pubsub.publisher on this workspace's warm topic"
  }

  # --- The job: the API may start it, and that grant is the API's, not the runner's.
  assert {
    condition = (google_cloud_run_v2_job_iam_member.api_executes.role == "roles/run.jobsExecutorWithOverrides" &&
      google_cloud_run_v2_job_iam_member.api_executes.name == "specplan-ws-ws-a" &&
      google_cloud_run_v2_job_iam_member.api_executes.project == "example-project" &&
      google_cloud_run_v2_job_iam_member.api_executes.location == "us-central1" &&
      google_cloud_run_v2_job_iam_member.api_executes.member == "serviceAccount:api@example-project.iam.gserviceaccount.com" &&
    length(google_cloud_run_v2_job_iam_member.api_executes.condition) == 0)
    error_message = "the API holds roles/run.jobsExecutorWithOverrides on this workspace's job; the plan identity holds nothing on it"
  }
}

# With nothing optional set, the optional grants are absent: the smallest
# workspace holds its state read, its two platform bucket grants, and no more.
run "a_plain_workspace_has_no_optional_grant" {
  command = plan
  variables {
    read_scopes             = []
    extra_read_actions      = []
    third_party_credentials = {}
    warm_runner             = false
    plan_policy_archive     = null
  }
  assert {
    condition = (length(google_project_iam_custom_role.reader) == 0 && length(google_project_iam_member.reader) == 0 &&
      length(google_secret_manager_secret_iam_member.runner) == 0 &&
      length(google_storage_bucket_iam_member.runner_policy_archive) == 0 &&
      length(google_pubsub_subscription_iam_member.runner_subscribes) == 0 &&
    length(google_pubsub_topic_iam_member.api_publishes) == 0)
    error_message = "no read scope, secret, policy archive, or warm runner: no grant for any of them, and no project role at all"
  }
}

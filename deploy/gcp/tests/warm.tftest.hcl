# deploy/gcp's warm runner switch (workspaces.<name>.warm_runner, and
# sample_estate_warm_runner for the sample's primary workspace), offline with
# mocked providers: `tofu test` or `terraform test` in deploy/gcp. Off, nothing
# changes: no Pub/Sub API, no warm settings for the API, no worker pool, no
# warm_runners output. On, exactly the warm workspaces get one. The module's
# own resources are tested in modules/gcp-workspace/tests/warm.tftest.hcl; the
# real deployment is in docs/validation-gcp.md.

mock_provider "google" {
  mock_data "google_project" {
    defaults = {
      number          = "123456789012"
      billing_account = "000000-000000-000000"
    }
  }
  mock_data "google_storage_bucket" {
    defaults = { uniform_bucket_level_access = true }
  }
  mock_data "google_client_openid_userinfo" {
    defaults = { email = "deployer@example-project.iam.gserviceaccount.com" }
  }
  mock_data "google_project_iam_policy" {
    defaults = {
      policy_data = "{\"bindings\":[{\"role\":\"roles/owner\",\"members\":[\"serviceAccount:deployer@example-project.iam.gserviceaccount.com\"]}]}"
    }
  }
  mock_data "google_project_service" {
    defaults = { id = "example-project/enabled" }
  }
  mock_data "google_cloud_run_locations" {
    defaults = { locations = ["us-central1", "europe-west1"] }
  }
  mock_resource "google_service_account" {
    defaults = {
      email  = "specplan-sa@example-project.iam.gserviceaccount.com"
      member = "serviceAccount:specplan-sa@example-project.iam.gserviceaccount.com"
      name   = "projects/example-project/serviceAccounts/specplan-sa@example-project.iam.gserviceaccount.com"
    }
  }
  mock_resource "google_project_iam_custom_role" {
    defaults = { id = "projects/example-project/roles/specplan_role" }
  }
  mock_resource "google_firestore_database" {
    defaults = {
      id = "projects/example-project/databases/specplan-records"
    }
  }
  mock_resource "google_pubsub_topic" {
    defaults = { id = "projects/example-project/topics/specplan-ws-ws-a-warm" }
  }
  mock_resource "google_pubsub_subscription" {
    defaults = { id = "projects/example-project/subscriptions/specplan-ws-ws-a-warm" }
  }
}

mock_provider "random" {}

mock_provider "time" {}

variables {
  project_id = "example-project"
  region     = "us-central1"
  workspaces = {
    ws-a = { state_locations = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }] }
    ws-b = { state_locations = [{ backend = "gcs", bucket = "state", prefix = "ws-b/" }] }
  }
}

# On a first apply (this run starts from an empty state) the region can't be
# read at plan time, before the platform has enabled the Cloud Run API: it is
# read during the apply, once the APIs are on (module.platform.project_with_apis
# is unknown until then), before any workspace, and so any worker pool, is
# created.
run "region_without_cloud_run_is_refused_on_a_first_apply" {
  command = apply
  variables {
    region = "antarctica-south1"
    workspaces = {
      ws-a = { state_locations = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }], warm_runner = true }
    }
  }
  override_data {
    target = data.google_cloud_run_locations.warm[0]
    values = { locations = ["us-central1"] }
  }
  expect_failures = [data.google_cloud_run_locations.warm]
}

run "off_by_default" {
  command = apply

  assert {
    condition     = !contains(keys(module.platform.stores), "warm_topics") && !contains(keys(module.platform.stores), "warm_workspaces")
    error_message = "without a warm runner the API's stores are unchanged: ${jsonencode(module.platform.stores)}"
  }
  assert {
    condition     = length(local.warm_workspaces) == 0 && length(data.google_cloud_run_locations.warm) == 0
    error_message = "no warm workspace, no region read"
  }
  assert {
    condition     = output.warm_runners == null
    error_message = "warm_runners is null without a warm runner"
  }
  assert {
    condition     = !strcontains(output.estimated_idle_cost, "Warm runner")
    error_message = "the idle cost note mentions no warm runner"
  }
  assert {
    condition     = alltrue([for ws, m in module.workspace : m.warm_runner == null && !contains(keys(m.runner_environment), "SPECPLAN_RUN_CLAIM")])
    error_message = "no workspace has a worker pool or claims runs"
  }
}

run "on_for_one_workspace" {
  command = apply
  variables {
    workspaces = {
      ws-a = { state_locations = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }], warm_runner = true }
      ws-b = { state_locations = [{ backend = "gcs", bucket = "state", prefix = "ws-b/" }] }
    }
  }

  assert {
    condition = (module.platform.stores.warm_topics == "projects/example-project/topics/specplan-ws-{workspace}-warm" &&
    module.platform.stores.warm_workspaces == "ws-a")
    error_message = "the API is told where to offer ws-a's runs, and only ws-a's: ${jsonencode(module.platform.stores)}"
  }
  assert {
    condition     = jsondecode(module.platform.api_settings.SPECPLAN_STORES) == module.platform.stores
    error_message = "the API's SPECPLAN_STORES carries the warm settings"
  }
  assert {
    condition     = module.workspace["ws-a"].warm_runner.name == "specplan-wp-ws-a" && module.workspace["ws-b"].warm_runner == null
    error_message = "only ws-a has a worker pool"
  }
  assert {
    condition = (module.workspace["ws-a"].runner_environment.SPECPLAN_RUN_CLAIM == "true" &&
    !contains(keys(module.workspace["ws-b"].runner_environment), "SPECPLAN_RUN_CLAIM"))
    error_message = "only ws-a's job claims its runs"
  }
  assert {
    condition = (toset(keys(output.warm_runners)) == toset(["ws-a"]) && output.warm_runners["ws-a"].kind == "cloud_run_worker_pool" &&
      output.warm_runners["ws-a"].name == "specplan-wp-ws-a" &&
    strcontains(output.warm_runners["ws-a"].fixed_monthly_cost, "about 33 USD") && strcontains(output.warm_runners["ws-a"].fixed_monthly_cost, "1 vCPU and 1Gi"))
    error_message = "warm_runners: ${jsonencode(output.warm_runners)}"
  }
  assert {
    condition     = strcontains(output.estimated_idle_cost, "Warm runners, on top of the following: ws-a, about 33 USD")
    error_message = "the idle cost note names the warm runners: ${output.estimated_idle_cost}"
  }
  assert {
    condition     = length(data.google_cloud_run_locations.warm) == 1
    error_message = "the region is checked when a warm runner is on"
  }
}

run "pubsub_api_only_when_needed" {
  command = plan
  variables {
    workspaces = {
      ws-a = { state_locations = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }], warm_runner = true }
    }
  }
  assert {
    condition     = contains(module.platform.services, "pubsub.googleapis.com")
    error_message = "the Pub/Sub API is enabled when a workspace has a warm runner"
  }
}

run "pubsub_api_not_enabled_without_a_warm_runner" {
  command = plan
  assert {
    condition     = !contains(module.platform.services, "pubsub.googleapis.com")
    error_message = "the Pub/Sub API is not enabled without a warm runner"
  }
}

# On a deployment whose APIs are on, the region is read at plan time, and a
# region without Cloud Run is refused before anything changes. (The first
# apply's case is the file's first run.)
run "region_without_cloud_run_is_refused" {
  command = plan
  variables {
    region = "antarctica-south1"
    workspaces = {
      ws-a = { state_locations = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }], warm_runner = true }
    }
  }
  override_data {
    target = data.google_cloud_run_locations.warm[0]
    values = { locations = ["us-central1"] }
  }
  expect_failures = [data.google_cloud_run_locations.warm]
}

run "sample_estate_warm_runner_needs_the_sample_estate" {
  command = plan
  variables {
    sample_estate_warm_runner = true
  }
  expect_failures = [terraform_data.validation]
}

run "sample_estate_warm_runner_is_the_primary_workspace_only" {
  command = plan
  variables {
    deploy_sample_estate      = true
    sample_estate_warm_runner = true
    admins                    = ["google:admin@example.com"]
  }
  assert {
    condition     = local.warm_workspaces == tolist(["payments-dev"])
    error_message = "warm workspaces: ${jsonencode(local.warm_workspaces)}"
  }
  assert {
    condition     = local.workspaces["payments-dev"].warm_runner && !local.workspaces["network-prod"].warm_runner
    error_message = "only payments-dev's warm runner is on"
  }
  assert {
    condition     = module.workspace["payments-dev"].warm_runner != null && module.workspace["network-prod"].warm_runner == null
    error_message = "the workspace modules agree"
  }
}

run "sample_estate_has_no_warm_runner_by_default" {
  command = plan
  variables {
    deploy_sample_estate = true
    admins               = ["google:admin@example.com"]
  }
  assert {
    condition     = length(local.warm_workspaces) == 0 && !local.workspaces["payments-dev"].warm_runner
    error_message = "the sample's warm runner is off by default"
  }
}

# A workspace may raise its warm instance's size, and the cost note follows it.
run "a_larger_warm_size_is_priced_as_such" {
  command = plan
  variables {
    workspaces = {
      ws-a = { state_locations = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }], warm_runner = true, warm_runner_size = { cpu = "2", memory = "4Gi" } }
      ws-b = { state_locations = [{ backend = "gcs", bucket = "state", prefix = "ws-b/" }], warm_runner = true }
    }
  }
  assert {
    condition = (strcontains(output.warm_runners["ws-a"].fixed_monthly_cost, "about 72 USD") && strcontains(output.warm_runners["ws-a"].fixed_monthly_cost, "about 86 USD") &&
    strcontains(output.warm_runners["ws-b"].fixed_monthly_cost, "about 33 USD") && strcontains(output.warm_runners["ws-b"].fixed_monthly_cost, "about 39 USD"))
    error_message = "each warm runner is priced at its own size: ${jsonencode(output.warm_runners)}"
  }
}

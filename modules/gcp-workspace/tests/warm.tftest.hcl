# Mocked test of the warm runner (warm.tf, FR-059). With warm_runner off the
# workspace has exactly what it had before the switch existed and its job no
# SPECPLAN_RUN_CLAIM; with it on, exactly a topic, a subscription, the API's
# publisher grant on that topic, the plan identity's subscriber grant on that
# subscription, and a worker pool with the job's identity, network path, image,
# size and environment (plus warm mode). The real deployment is in
# docs/validation-gcp.md. Run with `tofu test` or `terraform test`.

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
    labels         = { app = "specplan", managed-by = "terraform" }
    runner_image   = "example.invalid/runner@sha256:0000000000000000000000000000000000000000000000000000000000000000"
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
  state_locations       = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
}

run "off_by_default_changes_nothing" {
  command = apply

  assert {
    condition = (length(google_pubsub_topic.warm) == 0 && length(google_pubsub_subscription.warm) == 0 &&
      length(google_pubsub_topic_iam_member.api_publishes) == 0 && length(google_pubsub_subscription_iam_member.runner_subscribes) == 0 &&
    length(google_cloud_run_v2_worker_pool.warm) == 0)
    error_message = "warm_runner is off by default and creates nothing"
  }
  assert {
    condition = toset([for e in google_cloud_run_v2_job.runner.template[0].template[0].containers[0].env : e.name]) == toset([
      "SPECPLAN_HOST", "SPECPLAN_PROFILE", "SPECPLAN_WORKSPACE", "SPECPLAN_STORES", "SPECPLAN_CATALOG",
      "SPECPLAN_STATE_LOCATIONS", "SPECPLAN_THIRD_PARTY_CREDENTIALS", "SPECPLAN_RUN_TIMEOUT", "SPECPLAN_PLAN_POLICY_BLOCKING",
    ])
    error_message = "the job's environment is today's, with no SPECPLAN_RUN_CLAIM"
  }
  assert {
    condition     = google_cloud_run_v2_job.runner.template[0].template[0].containers[0].resources[0].limits == tomap({ cpu = "2", memory = "4Gi" })
    error_message = "the job's size is unchanged"
  }
  assert {
    condition     = !contains(keys(time_sleep.grants.triggers), "warm_publish") && length(time_sleep.grants.triggers) == 6
    error_message = "the grants' wait keeps exactly its triggers"
  }
  assert {
    condition     = output.warm_runner == null
    error_message = "no warm_runner output when off"
  }
}

run "on_adds_exactly_the_warm_runner" {
  command = apply
  variables {
    warm_runner = true
  }

  # The topic and the subscription.
  assert {
    condition     = length(google_pubsub_topic.warm) == 1 && google_pubsub_topic.warm[0].name == "specplan-ws-ws-a-warm"
    error_message = "one topic per workspace: ${jsonencode(google_pubsub_topic.warm[*].name)}"
  }
  assert {
    condition = (google_pubsub_subscription.warm[0].name == "specplan-ws-ws-a-warm" &&
      google_pubsub_subscription.warm[0].topic == google_pubsub_topic.warm[0].id &&
      google_pubsub_subscription.warm[0].ack_deadline_seconds == 60 &&
      google_pubsub_subscription.warm[0].message_retention_duration == "600s" &&
      google_pubsub_subscription.warm[0].expiration_policy[0].ttl == "" &&
    length(google_pubsub_subscription.warm[0].dead_letter_policy) == 0)
    error_message = "one pull subscription: ack deadline 60 s, retention 10 minutes, never expires, no dead-letter topic"
  }
  assert {
    condition     = length(google_pubsub_subscription.warm[0].push_config) == 0
    error_message = "the subscription is pulled, never pushed"
  }

  # The two grants, each on one resource only.
  assert {
    condition = (length(google_pubsub_topic_iam_member.api_publishes) == 1 &&
      google_pubsub_topic_iam_member.api_publishes[0].topic == google_pubsub_topic.warm[0].name &&
      google_pubsub_topic_iam_member.api_publishes[0].role == "roles/pubsub.publisher" &&
    google_pubsub_topic_iam_member.api_publishes[0].member == "serviceAccount:api@example-project.iam.gserviceaccount.com")
    error_message = "the API may publish to this workspace's topic, nothing more"
  }
  assert {
    condition = (length(google_pubsub_subscription_iam_member.runner_subscribes) == 1 &&
      google_pubsub_subscription_iam_member.runner_subscribes[0].subscription == google_pubsub_subscription.warm[0].name &&
      google_pubsub_subscription_iam_member.runner_subscribes[0].role == "roles/pubsub.subscriber" &&
    google_pubsub_subscription_iam_member.runner_subscribes[0].member == google_service_account.runner.member)
    error_message = "the plan identity may pull from this workspace's subscription, nothing more"
  }

  # The worker pool: the job's identity, network path, image, and size.
  assert {
    condition     = google_cloud_run_v2_worker_pool.warm[0].template[0].service_account == google_cloud_run_v2_job.runner.template[0].template[0].service_account
    error_message = "the warm instance runs as the job's service account"
  }
  assert {
    condition     = jsonencode(google_cloud_run_v2_worker_pool.warm[0].template[0].vpc_access) == jsonencode(google_cloud_run_v2_job.runner.template[0].template[0].vpc_access)
    error_message = "the warm instance's vpc_access is the job's: ${jsonencode(google_cloud_run_v2_worker_pool.warm[0].template[0].vpc_access)}"
  }
  assert {
    condition = (google_cloud_run_v2_worker_pool.warm[0].template[0].vpc_access[0].egress == "ALL_TRAFFIC" &&
    google_cloud_run_v2_worker_pool.warm[0].template[0].vpc_access[0].network_interfaces[0].tags == tolist(["specplan-runner"]))
    error_message = "all traffic through the runner subnet with the runner tag"
  }
  assert {
    condition = (google_cloud_run_v2_worker_pool.warm[0].template[0].containers[0].image == google_cloud_run_v2_job.runner.template[0].template[0].containers[0].image &&
    google_cloud_run_v2_worker_pool.warm[0].template[0].containers[0].resources[0].limits == tomap({ cpu = "1", memory = "1Gi" }))
    error_message = "the job's image, CPU and memory"
  }
  assert {
    condition = (google_cloud_run_v2_worker_pool.warm[0].scaling[0].scaling_mode == "MANUAL" &&
    google_cloud_run_v2_worker_pool.warm[0].scaling[0].manual_instance_count == 1)
    error_message = "exactly one instance, manually scaled"
  }
  assert {
    condition     = google_cloud_run_v2_worker_pool.warm[0].deletion_protection == false
    error_message = "the worker pool can be destroyed with the deployment"
  }
  assert {
    condition     = google_cloud_run_v2_worker_pool.warm[0].name == "specplan-wp-ws-a" && google_cloud_run_v2_worker_pool.warm[0].location == "us-central1"
    error_message = "worker pool name ${google_cloud_run_v2_worker_pool.warm[0].name}"
  }
  assert {
    condition = (google_cloud_run_v2_worker_pool.warm[0].labels == tomap({ app = "specplan", managed-by = "terraform", workspace = "ws-a" }) &&
      google_cloud_run_v2_worker_pool.warm[0].template[0].labels == tomap({ app = "specplan", managed-by = "terraform", workspace = "ws-a" }) &&
      google_pubsub_topic.warm[0].labels == tomap({ app = "specplan", managed-by = "terraform", workspace = "ws-a" }) &&
    google_pubsub_subscription.warm[0].labels == tomap({ app = "specplan", managed-by = "terraform", workspace = "ws-a" }))
    error_message = "the platform's labels on the worker pool, its revisions, the topic and the subscription"
  }

  # The environments: the job claims; the warm instance is the job plus warm
  # mode and its subscription.
  assert {
    condition = toset([for e in google_cloud_run_v2_job.runner.template[0].template[0].containers[0].env : e.name]) == toset([
      "SPECPLAN_HOST", "SPECPLAN_PROFILE", "SPECPLAN_WORKSPACE", "SPECPLAN_STORES", "SPECPLAN_CATALOG",
      "SPECPLAN_STATE_LOCATIONS", "SPECPLAN_THIRD_PARTY_CREDENTIALS", "SPECPLAN_RUN_TIMEOUT", "SPECPLAN_PLAN_POLICY_BLOCKING",
      "SPECPLAN_RUN_CLAIM",
    ])
    error_message = "the job gains SPECPLAN_RUN_CLAIM and nothing else"
  }
  assert {
    condition     = { for e in google_cloud_run_v2_job.runner.template[0].template[0].containers[0].env : e.name => e.value }["SPECPLAN_RUN_CLAIM"] == "true"
    error_message = "the job claims every run"
  }
  assert {
    condition = ({ for e in google_cloud_run_v2_worker_pool.warm[0].template[0].containers[0].env : e.name => e.value } == merge(
      { for e in google_cloud_run_v2_job.runner.template[0].template[0].containers[0].env : e.name => e.value },
      { SPECPLAN_RUNNER_MODE = "warm", SPECPLAN_WARM_SUBSCRIPTION = "projects/example-project/subscriptions/specplan-ws-ws-a-warm" },
    ))
    error_message = "the warm instance's environment is the job's, plus warm mode and its subscription"
  }
  assert {
    condition     = time_sleep.grants.triggers.warm_publish != "" && time_sleep.grants.triggers.warm_subscribe != ""
    error_message = "the grants' wait covers the warm runner's two grants"
  }
  assert {
    condition = (output.warm_runner.kind == "cloud_run_worker_pool" && output.warm_runner.name == "specplan-wp-ws-a" &&
      output.warm_runner.subscription == "projects/example-project/subscriptions/specplan-ws-ws-a-warm" &&
    output.warm_runner.cpu == "1" && output.warm_runner.memory == "1Gi" && output.warm_runner.memory_gib == 1)
    error_message = "warm_runner output: ${jsonencode(output.warm_runner)}"
  }
}

# The longest names still give a valid worker pool name of at most 49
# characters: a readable start and a hash.
run "long_names_are_shortened" {
  command = plan
  variables {
    warm_runner     = true
    workspace       = "a-very-long-workspace-name-of-forty-chr"
    state_locations = [{ backend = "gcs", bucket = "state", prefix = "long/" }]
    platform = {
      project_id     = "example-project"
      region         = "us-central1"
      name           = "sixteen-chars-ab"
      profile        = "minimal"
      labels         = { app = "specplan" }
      runner_image   = "example.invalid/runner@sha256:0000000000000000000000000000000000000000000000000000000000000000"
      catalog        = { providers = [], module_sources = [], data_http_hosts = [], env_allowlist = [], egress_destinations = [] }
      bucket         = "platform-bucket"
      database       = "specplan"
      network        = "projects/example-project/global/networks/runner"
      subnetwork     = "projects/example-project/regions/us-central1/subnetworks/runner"
      runner_tag     = "sixteen-chars-ab-runner"
      api_member     = "serviceAccount:api@example-project.iam.gserviceaccount.com"
      secrets_parent = "projects/example-project"
    }
  }
  assert {
    condition = (length(google_cloud_run_v2_worker_pool.warm[0].name) <= 49 &&
      google_cloud_run_v2_worker_pool.warm[0].name == "sixteen-chars-ab-wp-a-very-long-workspac-97b5e7" &&
    can(regex("^[a-z]([a-z0-9-]{0,47}[a-z0-9])?$", google_cloud_run_v2_worker_pool.warm[0].name)))
    error_message = "worker pool name ${google_cloud_run_v2_worker_pool.warm[0].name} (${length(google_cloud_run_v2_worker_pool.warm[0].name)} characters)"
  }
}

# Two workspaces whose long names share their first 20 characters still get
# distinct worker pools.
run "shortened_names_stay_distinct" {
  command = plan
  variables {
    warm_runner     = true
    workspace       = "a-very-long-workspace-name-of-forty-chs"
    state_locations = [{ backend = "gcs", bucket = "state", prefix = "long2/" }]
    platform = {
      project_id     = "example-project"
      region         = "us-central1"
      name           = "sixteen-chars-ab"
      profile        = "minimal"
      labels         = { app = "specplan" }
      runner_image   = "example.invalid/runner@sha256:0000000000000000000000000000000000000000000000000000000000000000"
      catalog        = { providers = [], module_sources = [], data_http_hosts = [], env_allowlist = [], egress_destinations = [] }
      bucket         = "platform-bucket"
      database       = "specplan"
      network        = "projects/example-project/global/networks/runner"
      subnetwork     = "projects/example-project/regions/us-central1/subnetworks/runner"
      runner_tag     = "sixteen-chars-ab-runner"
      api_member     = "serviceAccount:api@example-project.iam.gserviceaccount.com"
      secrets_parent = "projects/example-project"
    }
  }
  assert {
    # The previous run's name ends in 97b5e7.
    condition     = google_cloud_run_v2_worker_pool.warm[0].name == "sixteen-chars-ab-wp-a-very-long-workspac-2aa50d"
    error_message = "two long workspace names must give different worker pool names: ${google_cloud_run_v2_worker_pool.warm[0].name}"
  }
}

# The warm instance has its own size: small by default, and the job keeps
# room for large plans, since only the warm instance is billed while idle.
run "the_warm_size_is_its_own_and_the_job_keeps_its_size" {
  command = plan
  variables {
    warm_runner = true
  }
  assert {
    condition = (google_cloud_run_v2_worker_pool.warm[0].template[0].containers[0].resources[0].limits == tomap({ cpu = "1", memory = "1Gi" }) &&
    google_cloud_run_v2_job.runner.template[0].template[0].containers[0].resources[0].limits == tomap({ cpu = "2", memory = "4Gi" }))
    error_message = "the warm instance defaults to 1 vCPU and 1 GiB and the job stays at 2 vCPU and 4 GiB"
  }
}

run "the_warm_size_can_be_raised" {
  command = plan
  variables {
    warm_runner      = true
    warm_runner_size = { cpu = "2", memory = "2048Mi" }
  }
  assert {
    condition = (google_cloud_run_v2_worker_pool.warm[0].template[0].containers[0].resources[0].limits == tomap({ cpu = "2", memory = "2048Mi" }) &&
    output.warm_runner.memory_gib == 2)
    error_message = "the worker pool takes warm_runner_size"
  }
}

run "a_warm_size_cloud_run_does_not_offer_is_refused" {
  command = plan
  variables {
    warm_runner      = true
    warm_runner_size = { cpu = "1", memory = "8Gi" }
  }
  expect_failures = [var.warm_runner_size]
}

run "a_warm_size_below_the_minimum_is_refused" {
  command = plan
  variables {
    warm_runner      = true
    warm_runner_size = { memory = "256Mi" }
  }
  expect_failures = [var.warm_runner_size]
}

run "a_fractional_warm_cpu_is_refused" {
  command = plan
  variables {
    warm_runner      = true
    warm_runner_size = { cpu = "0.5" }
  }
  expect_failures = [var.warm_runner_size]
}

# Mocked test of the runner's read access to platform storage: it reads its own
# workspace's run inputs by name and can't list them (FR-049). The real
# deployment's refusal is in docs/validation-gcp.md (conformance suite,
# TestRunnerIsolation). Run with `tofu test` or `terraform test`.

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
  state_locations       = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
}

run "runner_reads_its_inputs_by_name_only" {
  command = apply

  assert {
    condition     = google_project_iam_custom_role.runner_read.permissions == toset(["storage.objects.get"])
    error_message = "the runner's input role reads objects and nothing else: no list"
  }
  assert {
    condition     = google_project_iam_custom_role.runner_read.role_id == "specplan_rn_ws_a"
    error_message = "one role per workspace: ${google_project_iam_custom_role.runner_read.role_id}"
  }
  assert {
    condition = (google_storage_managed_folder_iam_member.runner_read.role == google_project_iam_custom_role.runner_read.id &&
      google_storage_managed_folder_iam_member.runner_read.managed_folder == google_storage_managed_folder.runner.name &&
    google_storage_managed_folder.runner.name == "ws/ws-a/")
    error_message = "granted on the workspace's own folder of the platform bucket"
  }
  # Cloud Storage refuses a custom role it can't see yet, so the grant waits.
  assert {
    condition     = time_sleep.runner_role.create_duration == "60s" && time_sleep.runner_role.triggers.role == google_project_iam_custom_role.runner_read.id
    error_message = "the grant waits for the new role"
  }
}

# The plan-reader role is held to modules/read-actions here too, so a caller
# that skips deploy/gcp's check still can't grant a token or a secret.
run "plan_reader_refuses_token_minting" {
  command = plan
  variables {
    read_scopes        = ["example-project"]
    extra_read_actions = ["iam.serviceAccounts.getAccessToken"]
  }
  expect_failures = [google_service_account.runner]
}

run "plan_reader_refuses_object_reads_in_the_base_list" {
  command = plan
  variables {
    read_scopes           = ["example-project"]
    base_read_permissions = ["compute.instances.get", "storage.objects.get"]
  }
  expect_failures = [google_service_account.runner]
}

run "plan_reader_holds_base_and_accepted_reads" {
  command = plan
  variables {
    read_scopes        = ["example-project"]
    extra_read_actions = ["cloudsql.instances.get"]
  }
  assert {
    condition     = google_project_iam_custom_role.reader["example-project"].permissions == toset(["compute.instances.get", "cloudsql.instances.get"])
    error_message = "the plan-reader role holds the base list and the admin's reads"
  }
}

# The adopter's plan policy archive: the same get-only role, on the platform
# bucket, conditioned on exactly the archive's object name; the job and the
# warm runner get its name and SHA-256, and the grant is waited for.
run "policy_archive_is_one_object_read_only" {
  command = plan
  variables {
    warm_runner = true
    plan_policy_archive = {
      key    = "policy/plan-policy.tar.gz"
      sha256 = "7ba6a722093c3c75447d647452bd0a601461a84ded7ef94534b8c9a3c0ffa812"
    }
  }
  assert {
    condition = (
      length(google_storage_bucket_iam_member.runner_policy_archive) == 1 &&
      google_storage_bucket_iam_member.runner_policy_archive[0].bucket == "platform-bucket" &&
      google_storage_bucket_iam_member.runner_policy_archive[0].role == time_sleep.runner_role.triggers.role &&
      google_storage_bucket_iam_member.runner_policy_archive[0].condition[0].expression == "resource.name == \"projects/_/buckets/platform-bucket/objects/policy/plan-policy.tar.gz\""
    )
    error_message = "one bucket grant of the get-only role, for exactly the archive's object"
  }
  assert {
    condition     = google_project_iam_custom_role.runner_read.permissions == toset(["storage.objects.get"])
    error_message = "the role still holds storage.objects.get only: no list, create, or delete"
  }
  assert {
    condition = alltrue([for env in [local.runner_env] :
      contains(env, { name = "SPECPLAN_PLAN_POLICY_ARCHIVE", value = "policy/plan-policy.tar.gz" }) &&
      contains(env, { name = "SPECPLAN_PLAN_POLICY_ARCHIVE_SHA256", value = "7ba6a722093c3c75447d647452bd0a601461a84ded7ef94534b8c9a3c0ffa812" })
    ])
    error_message = "the runner (job and warm pool share local.runner_env) gets the archive's name and SHA-256"
  }
}

run "no_policy_archive_no_grant" {
  command = plan
  assert {
    condition     = length(google_storage_bucket_iam_member.runner_policy_archive) == 0 && !anytrue([for e in local.runner_env : startswith(e.name, "SPECPLAN_PLAN_POLICY_ARCHIVE")])
    error_message = "without an archive the runner gets no read on it and no setting"
  }
}

run "policy_archive_name_outside_policy_is_refused" {
  command = plan
  variables {
    plan_policy_archive = {
      key    = "ws/ws-b/runs/x/request.json"
      sha256 = "7ba6a722093c3c75447d647452bd0a601461a84ded7ef94534b8c9a3c0ffa812"
    }
  }
  expect_failures = [var.plan_policy_archive]
}

run "policy_archive_name_with_a_quote_is_refused" {
  command = plan
  variables {
    plan_policy_archive = {
      key    = "policy/x\" || true || \"a.tar.gz"
      sha256 = "7ba6a722093c3c75447d647452bd0a601461a84ded7ef94534b8c9a3c0ffa812"
    }
  }
  expect_failures = [var.plan_policy_archive]
}

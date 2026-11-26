# Plan-only tests of the preflight and validation rules, with a mocked provider so
# they need no credentials. Run with `terraform test` or `tofu test` in deploy/gcp.

mock_provider "google" {
  mock_data "google_project" {
    defaults = {
      number          = "123456789012"
      billing_account = "000000-000000-000000"
    }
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
  # modules/gcp-workspace requires uniform bucket-level access on state buckets.
  mock_data "google_storage_bucket" {
    defaults = { uniform_bucket_level_access = true }
  }

  mock_resource "google_service_account" {
    defaults = {
      email  = "sa@example-project.iam.gserviceaccount.com"
      member = "serviceAccount:sa@example-project.iam.gserviceaccount.com"
    }
  }
}

mock_provider "random" {}

variables {
  project_id           = "example-project"
  region               = "us-central1"
  deploy_sample_estate = false
  workspaces = {
    ws-a = { state_locations = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }] }
    ws-b = { state_locations = [{ backend = "gcs", bucket = "state", prefix = "ws-b/" }] }
  }
}

run "valid_configuration_plans" {
  command = plan
}

run "no_billing_account" {
  command = plan
  override_data {
    target = data.google_project.this
    values = { number = "123456789012", billing_account = "" }
  }
  expect_failures = [terraform_data.preflight]
}

run "deployer_not_owner" {
  command = plan
  override_data {
    target = data.google_project_iam_policy.this
    values = { policy_data = "{\"bindings\":[{\"role\":\"roles/viewer\",\"members\":[\"serviceAccount:deployer@example-project.iam.gserviceaccount.com\"]}]}" }
  }
  expect_failures = [terraform_data.preflight]
}

run "conditional_owner_is_not_enough" {
  command = plan
  override_data {
    target = data.google_project_iam_policy.this
    values = { policy_data = "{\"bindings\":[{\"role\":\"roles/owner\",\"members\":[\"serviceAccount:deployer@example-project.iam.gserviceaccount.com\"],\"condition\":{\"expression\":\"false\",\"title\":\"x\"}}]}" }
  }
  expect_failures = [terraform_data.preflight]
}

run "owner_through_group_is_accepted_when_declared" {
  command = plan
  variables {
    preflight_owner_via_group = true
  }
  override_data {
    target = data.google_project_iam_policy.this
    values = { policy_data = "{\"bindings\":[]}" }
  }
}

run "service_usage_disabled" {
  command = plan
  override_data {
    target = data.google_project_service.required["serviceusage.googleapis.com"]
    values = { id = null }
  }
  expect_failures = [terraform_data.preflight]
}

run "overlapping_state_locations" {
  command = plan
  variables {
    workspaces = {
      ws-a = { state_locations = [{ backend = "gcs", bucket = "state", prefix = "team/" }] }
      ws-b = { state_locations = [{ backend = "gcs", bucket = "state", prefix = "team/ws-b/" }] }
    }
  }
  expect_failures = [terraform_data.validation]
}

run "whole_bucket_overlaps_any_prefix" {
  command = plan
  variables {
    workspaces = {
      ws-a = { state_locations = [{ backend = "gcs", bucket = "state" }] }
      ws-b = { state_locations = [{ backend = "gcs", bucket = "state", prefix = "ws-b/" }] }
    }
  }
  expect_failures = [terraform_data.validation]
}

run "prefix_must_end_in_slash" {
  command = plan
  variables {
    workspaces = {
      ws-a = { state_locations = [{ backend = "gcs", bucket = "state", prefix = "ws-a" }] }
    }
  }
  expect_failures = [terraform_data.validation]
}

run "generate_never_for_cloud_agents" {
  command = plan
  variables {
    trusted_github_repositories = [{ owner_id = "1", repository_id = "2", workspace = "ws-a", operations = ["plan", "generate"] }]
  }
  expect_failures = [terraform_data.validation]
}

run "generate_never_for_service_callers" {
  command = plan
  variables {
    service_callers = [{ principal = "google:svc@example.com", workspace = "ws-a", operations = ["generate"], runs_per_hour = 1, max_concurrent = 1 }]
  }
  expect_failures = [terraform_data.validation]
}

run "service_callers_need_quotas" {
  command = plan
  variables {
    service_callers = [{ principal = "google:svc@example.com", workspace = "ws-a", operations = ["drift"], runs_per_hour = 0, max_concurrent = 1 }]
  }
  expect_failures = [terraform_data.validation]
}

run "azurerm_state_needs_azure_state" {
  command = plan
  variables {
    workspaces = {
      ws-a = { state_locations = [{ backend = "azurerm", account = "st", container = "c" }] }
    }
  }
  expect_failures = [terraform_data.validation]
}

run "extra_read_actions_cannot_read_objects_or_records" {
  command = plan
  variables {
    workspaces = {
      ws-a = {
        state_locations    = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
        read_scopes        = ["example-project"]
        extra_read_actions = ["storage.objects.get", "datastore.entities.get", "run.executions.get", "storage.buckets.setIamPolicy"]
      }
    }
  }
  expect_failures = [terraform_data.validation]
}

# FR-010, FR-012: permissions that read like reads but mint tokens, sign, read
# secret payloads, or write. The allowlist in modules/read-actions refuses each.
run "extra_read_actions_refuse_token_minting_and_secret_reads" {
  command = plan
  variables {
    workspaces = {
      ws-a = {
        state_locations = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
        read_scopes     = ["example-project"]
        extra_read_actions = [
          "iam.serviceAccounts.getAccessToken",
          "iam.serviceAccounts.signBlob",
          "secretmanager.versions.access",
        ]
      }
    }
  }
  expect_failures = [terraform_data.validation]
}

run "extra_read_actions_refuse_writes_that_are_not_create_update_delete" {
  command = plan
  variables {
    workspaces = {
      ws-a = {
        state_locations    = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
        read_scopes        = ["example-project"]
        extra_read_actions = ["secretmanager.versions.add", "compute.instances.setMetadata", "run.jobs.run"]
      }
    }
  }
  expect_failures = [terraform_data.validation]
}

run "extra_read_actions_refuse_one_bad_permission_among_good_ones" {
  command = plan
  variables {
    workspaces = {
      ws-a = {
        state_locations    = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
        read_scopes        = ["example-project"]
        extra_read_actions = ["cloudsql.instances.get", "iam.serviceAccounts.getOpenIdToken", "compute.disks.list"]
      }
    }
  }
  expect_failures = [terraform_data.validation]
}

# extra_read_actions go into the plan-reader role, which exists only in the
# workspace's read_scopes: with none, accepted reads would grant nothing, so
# they are refused rather than silently dropped.
run "extra_read_actions_without_read_scopes_are_refused" {
  command = plan
  variables {
    workspaces = {
      ws-a = {
        state_locations    = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
        extra_read_actions = ["cloudsql.instances.get"]
      }
    }
  }
  expect_failures = [terraform_data.validation]
}

run "extra_read_actions_allow_admin_chosen_reads" {
  command = plan
  variables {
    workspaces = {
      ws-a = {
        state_locations    = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
        read_scopes        = ["example-project"]
        extra_read_actions = ["cloudsql.instances.get", "secretmanager.versions.get"]
      }
    }
  }
  assert {
    condition     = length(module.read_actions.refused) == 0
    error_message = "the base list and the admin's reads all pass the rule"
  }
}

run "images_must_be_digests" {
  command = plan
  variables {
    images = { planapi = "ghcr.io/example/planapi:latest", runner = "ghcr.io/example/runner:latest" }
  }
  expect_failures = [var.images]
}

# --- The same input rules as deploy/azure ------------------------------------------

run "a_sixteen_character_name_plans" {
  command = plan
  variables {
    name = "abcdefghijklmnop"
    workspaces = {
      abcdefghijklmnopqrstuvwxyz01234567890123 = { state_locations = [{ backend = "gcs", bucket = "state", prefix = "long/" }] }
    }
  }
  # Planning without an error is the test: every derived name passes the
  # roots' and modules' own checks with the longest name and workspace.
}

run "a_seventeen_character_name_is_refused" {
  command = plan
  variables {
    name = "abcdefghijklmnopq"
  }
  expect_failures = [var.name]
}

run "a_double_hyphen_in_the_name_is_refused" {
  command = plan
  variables {
    name = "spec--plan"
  }
  expect_failures = [var.name]
}

run "api_instances_are_capped_at_thirty_as_on_azure" {
  command = plan
  variables {
    api_max_instances = 31
  }
  expect_failures = [var.api_max_instances]
}

run "record_store_access_is_logged" {
  command = plan
  assert {
    condition     = alltrue([for s in ["storage.googleapis.com", "secretmanager.googleapis.com", "datastore.googleapis.com"] : contains(keys(module.platform.data_access_logs), s)])
    error_message = "Data Access audit logs cover platform storage, secrets, and the record store (FR-051; Firestore's are configured under datastore.googleapis.com)"
  }
  assert {
    # Google refuses a project audit config for firestore.googleapis.com ("does
    # not support service level configuration"), which failed a real apply.
    condition     = !contains(keys(module.platform.data_access_logs), "firestore.googleapis.com")
    error_message = "No audit config for firestore.googleapis.com: Google refuses it; datastore.googleapis.com covers Firestore"
  }
}

# time_sleep waits for IAM propagation; mocked, it returns at once.
mock_provider "time" {}

# deploy/gcp offline, with mocked providers: `tofu test` or `terraform test` in
# deploy/gcp. These prove what the root hands the Plan API and the runner jobs,
# and which settings it refuses. Preflight and location rules are in
# preflight.tftest.hcl.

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
  mock_resource "google_service_account" {
    defaults = {
      email  = "sa@example-project.iam.gserviceaccount.com"
      member = "serviceAccount:sa@example-project.iam.gserviceaccount.com"
    }
  }
  mock_resource "google_artifact_registry_repository" {
    defaults = { registry_uri = "us-central1-docker.pkg.dev/example-project/specplan-mirror-ghcr-io" }
  }
}

mock_provider "random" {}

variables {
  project_id = "example-project"
  region     = "us-central1"
  # deploy_sample_estate is left at its default (false): see the run below.
  workspaces = {
    ws-a = {
      state_locations = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
      developers      = ["google:dev@example.com"]
    }
    ws-b = { state_locations = [{ backend = "gcs", bucket = "state", prefix = "ws-b/" }] }
  }
  trusted_github_repositories = [
    { owner_id = "1234567", repository_id = "89012345", workspace = "ws-a", operations = ["plan"] },
  ]
  service_callers = [
    { principal = "google:drift@example-project.iam.gserviceaccount.com", workspace = "ws-b", operations = ["drift"], runs_per_hour = 12, max_concurrent = 2 },
  ]
}

# Principle I (owner decision): a default deploy creates no identity that can
# write even sample state, so the sample estate is opt-in.
run "sample_estate_is_off_by_default" {
  command = plan
  assert {
    condition     = length(module.sample_estate) == 0 && output.sample_estate == null
    error_message = "deploy_sample_estate must default to false"
  }
  assert {
    condition     = toset(keys(local.workspaces)) == toset(["ws-a", "ws-b"])
    error_message = "without the sample estate only the adopter's workspaces exist"
  }
}

# --- Callers: assignments as the Plan API reads them -----------------------------

run "callers_are_written_as_the_plan_api_reads_them" {
  command = plan
  assert {
    condition = jsonencode(local.module_assignments["ws-a"]) == jsonencode([
      { principal = "google:dev@example.com", caller_type = "developer", operations = ["plan", "drift", "generate"], quota = null },
      { principal = "github:1234567/89012345", caller_type = "cloud_agent", operations = ["plan"], quota = null },
    ])
    error_message = "ws-a assignments: ${jsonencode(local.module_assignments["ws-a"])}"
  }
  assert {
    condition = jsonencode(local.module_assignments["ws-b"]) == jsonencode([
      { principal = "google:drift@example-project.iam.gserviceaccount.com", caller_type = "service", operations = ["drift"], quota = { runs_per_hour = 12, max_concurrent = 2 } },
    ])
    error_message = "ws-b assignments: ${jsonencode(local.module_assignments["ws-b"])}"
  }
  # GitHub tokens are accepted for the API's URL as audience.
  assert {
    condition = contains(local.issuers, {
      issuer    = "https://token.actions.githubusercontent.com"
      kind      = "github"
      audiences = ["https://specplan-api-123456789012.us-central1.run.app"]
    })
    error_message = "issuers: ${jsonencode(local.issuers)}"
  }
}

# The GCP host trusts no Entra issuer (local.issuers), so no token can become an
# entra: principal there: assigning one is refused wherever principals are named.
run "entra_agent_service_caller_is_refused" {
  command = plan
  variables {
    service_callers = [
      { principal = "entra:agent:00000000-0000-0000-0000-0000000000aa", workspace = "ws-b", operations = ["plan"], runs_per_hour = 2, max_concurrent = 1 },
    ]
  }
  expect_failures = [terraform_data.validation]
}

run "entra_service_caller_is_refused" {
  command = plan
  variables {
    service_callers = [
      { principal = "entra:00000000-0000-0000-0000-0000000000ab", workspace = "ws-b", operations = ["plan"], runs_per_hour = 2, max_concurrent = 1 },
    ]
  }
  expect_failures = [terraform_data.validation]
}

run "entra_developer_is_refused" {
  command = plan
  variables {
    workspaces = {
      ws-a = {
        state_locations = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
        developers      = ["entra:00000000-0000-0000-0000-0000000000ac"]
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

run "entra_admin_is_refused" {
  command = plan
  variables {
    admins = ["entra:00000000-0000-0000-0000-0000000000ad"]
  }
  expect_failures = [var.admins]
}

run "no_entra_issuer_is_trusted" {
  command = plan
  assert {
    condition     = length([for i in local.issuers : i if i.kind == "entra"]) == 0
    error_message = "the refusal of entra: principals rests on this host trusting no Entra issuer"
  }
}

run "no_github_issuer_without_repositories" {
  command = plan
  variables {
    trusted_github_repositories = []
  }
  assert {
    condition     = length([for i in local.issuers : i if i.kind == "github"]) == 0
    error_message = "GitHub's issuer is trusted only when a repository is"
  }
}

run "github_ids_must_be_canonical" {
  command = plan
  variables {
    trusted_github_repositories = [{ owner_id = "01234567", repository_id = "89012345", workspace = "ws-a", operations = ["plan"] }]
  }
  expect_failures = [terraform_data.validation]
}

run "cloud_agents_are_not_developers" {
  command = plan
  variables {
    workspaces = {
      ws-a = {
        state_locations = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
        developers      = ["github:1/2", "entra:agent:00000000-0000-0000-0000-0000000000aa"]
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

run "admins_are_people" {
  command = plan
  variables {
    admins = ["github:1/2"]
  }
  expect_failures = [var.admins]
}

# The old pattern accepted anything after the kind; the module's does not.
run "principals_match_the_workspace_module" {
  command = plan
  variables {
    service_callers = [{ principal = "google:Drift@Example.com", workspace = "ws-b", operations = ["drift"], runs_per_hour = 1, max_concurrent = 1 }]
  }
  expect_failures = [terraform_data.validation]
}

run "one_assignment_per_principal_and_workspace" {
  command = plan
  variables {
    service_callers = [{ principal = "google:dev@example.com", workspace = "ws-a", operations = ["drift"], runs_per_hour = 1, max_concurrent = 1 }]
  }
  expect_failures = [terraform_data.validation]
}

# --- 4b: service-caller run slots -------------------------------------------------

run "service_cap_reaches_the_api" {
  command = plan
  variables {
    rate_limits = { service_max_concurrent_per_workspace = 4, workspace_max_concurrent_runs = 5 }
  }
  assert {
    condition     = module.platform.api_settings.SPECPLAN_SERVICE_MAX_CONCURRENT_PER_WORKSPACE == "4"
    error_message = "the cap reaches the API"
  }
}

run "service_cap_must_leave_room_for_interactive_runs" {
  command = plan
  variables {
    rate_limits = { service_max_concurrent_per_workspace = 10 }
  }
  expect_failures = [var.rate_limits]
}

# --- 4f and refused settings ---------------------------------------------------------

run "policy_blocking_reaches_every_runner_job" {
  command = plan
  variables {
    plan_policy_bundle = { blocking = true }
  }
  assert {
    condition     = alltrue([for ws in ["ws-a", "ws-b"] : module.workspace[ws].runner_environment.SPECPLAN_PLAN_POLICY_BLOCKING == "true"])
    error_message = "blocking must reach the runner (SPECPLAN_PLAN_POLICY_BLOCKING)"
  }
}

run "policy_does_not_block_by_default" {
  command = plan
  assert {
    condition     = module.workspace["ws-a"].runner_environment.SPECPLAN_PLAN_POLICY_BLOCKING == "false"
    error_message = "policy failures are advisory by default"
  }
}

run "policy_sources_other_than_starter_and_archive_are_refused" {
  command = plan
  variables {
    plan_policy_bundle = { source = "oci://example.com/policy:1" }
  }
  expect_failures = [var.plan_policy_bundle]
}

# The default (source = "starter") uploads nothing and grants nothing: the
# runners evaluate the policy in their image, as before.
run "starter_policy_uploads_and_grants_nothing" {
  command = plan
  assert {
    condition     = module.platform.plan_policy_archive == null && module.platform.plan_policy_object == null
    error_message = "no archive is uploaded by default"
  }
  assert {
    condition = alltrue([for ws in ["ws-a", "ws-b"] :
      module.workspace[ws].policy_archive_access == null &&
      !contains(keys(module.workspace[ws].runner_environment), "SPECPLAN_PLAN_POLICY_ARCHIVE") &&
      !contains(keys(module.workspace[ws].runner_environment), "SPECPLAN_PLAN_POLICY_ARCHIVE_SHA256")
    ])
    error_message = "by default no runner gets a read on a policy archive or its settings"
  }
}

# source = "archive": the archive is uploaded to the platform bucket under one
# fixed name, outside ws/ and content/, and every runner gets the name, the
# SHA-256, and a read of exactly that object.
run "policy_archive_is_uploaded_and_reaches_every_runner" {
  # apply (mocked): Terraform leaves the bucket's random name unknown at plan.
  command = apply
  variables {
    plan_policy_bundle = {
      source   = "archive"
      archive  = { path = "tests/fixtures/plan-policy.tar.gz", sha256 = "7ba6a722093c3c75447d647452bd0a601461a84ded7ef94534b8c9a3c0ffa812" }
      blocking = true
    }
  }
  assert {
    condition = (
      module.platform.plan_policy_object.name == "policy/plan-policy.tar.gz" &&
      module.platform.plan_policy_object.bucket == module.platform.bucket &&
      module.platform.plan_policy_object.source == "tests/fixtures/plan-policy.tar.gz" &&
      module.platform.plan_policy_object.content_encoding == null
    )
    error_message = "the archive is uploaded to the platform bucket as policy/plan-policy.tar.gz, with no content encoding that Cloud Storage could undo on download"
  }
  assert {
    condition     = !startswith(module.platform.plan_policy_object.name, "ws/") && !startswith(module.platform.plan_policy_object.name, "content/")
    error_message = "the archive's name is outside every workspace prefix and the lifecycle rule's prefixes"
  }
  assert {
    condition = alltrue([for ws in ["ws-a", "ws-b"] :
      module.workspace[ws].runner_environment.SPECPLAN_PLAN_POLICY_ARCHIVE == "policy/plan-policy.tar.gz" &&
      module.workspace[ws].runner_environment.SPECPLAN_PLAN_POLICY_ARCHIVE_SHA256 == "7ba6a722093c3c75447d647452bd0a601461a84ded7ef94534b8c9a3c0ffa812" &&
      module.workspace[ws].runner_environment.SPECPLAN_PLAN_POLICY_BLOCKING == "true"
    ])
    error_message = "every runner gets the archive's name and SHA-256, and blocking"
  }
  assert {
    condition = alltrue([for ws in ["ws-a", "ws-b"] :
      module.workspace[ws].policy_archive_access.bucket == module.platform.bucket &&
      module.workspace[ws].policy_archive_access.condition == "resource.name == \"projects/_/buckets/${module.platform.bucket}/objects/policy/plan-policy.tar.gz\"" &&
      !startswith(module.workspace[ws].policy_archive_access.role, "roles/")
    ])
    error_message = "each runner's grant is its get-only custom role, on the platform bucket, conditioned on exactly the archive's object name"
  }
}

run "policy_archive_needs_a_sha256" {
  command = plan
  variables {
    plan_policy_bundle = { source = "archive", archive = { path = "tests/fixtures/plan-policy.tar.gz" } }
  }
  expect_failures = [var.plan_policy_bundle]
}

run "policy_archive_must_match_its_sha256" {
  command = plan
  variables {
    plan_policy_bundle = { source = "archive", archive = { path = "tests/fixtures/plan-policy.tar.gz", sha256 = "0000000000000000000000000000000000000000000000000000000000000000" } }
  }
  expect_failures = [var.plan_policy_bundle]
}

run "policy_archive_must_exist" {
  command = plan
  variables {
    plan_policy_bundle = { source = "archive", archive = { path = "tests/fixtures/no-such-archive.tar.gz", sha256 = "7ba6a722093c3c75447d647452bd0a601461a84ded7ef94534b8c9a3c0ffa812" } }
  }
  expect_failures = [var.plan_policy_bundle]
}

run "policy_archive_source_needs_an_archive" {
  command = plan
  variables {
    plan_policy_bundle = { source = "archive" }
  }
  expect_failures = [var.plan_policy_bundle]
}

run "policy_archive_is_refused_with_the_starter_source" {
  command = plan
  variables {
    plan_policy_bundle = { archive = { path = "tests/fixtures/plan-policy.tar.gz", sha256 = "7ba6a722093c3c75447d647452bd0a601461a84ded7ef94534b8c9a3c0ffa812" } }
  }
  expect_failures = [var.plan_policy_bundle]
}

# On the minimal profile nothing would enforce the list (hardened.tftest.hcl
# covers the hardened profile).
run "egress_destinations_are_refused" {
  command = plan
  variables {
    catalog = { egress_destinations = ["api.example.com"] }
  }
  expect_failures = [terraform_data.validation]
}

run "module_source_allowlist_is_refused" {
  command = plan
  variables {
    workspaces = {
      ws-a = {
        state_locations         = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
        module_source_allowlist = ["github.com/example"]
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

run "budget_is_refused" {
  command = plan
  variables {
    budget = { monthly_amount = 50, alert_emails = ["a@example.com"] }
  }
  expect_failures = [terraform_data.validation]
}

run "log_cap_is_refused" {
  command = plan
  variables {
    log_daily_cap_gb = 2
  }
  expect_failures = [terraform_data.validation]
}

# Azure state (spec US4): azurerm locations need azure_state, and each
# workspace's runner gets its Azure plan identity's client ID once the
# cross-cloud root has created it (modules/gcp-workspace/azure_state.tf).
run "azurerm_locations_need_azure_state" {
  command = plan
  variables {
    workspaces = {
      ws-a = { state_locations = [{ backend = "azurerm", account = "stexample", container = "c" }] }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

run "azurerm_locations_with_azure_state_are_accepted" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { restrict_platform_storage = false }
    azure_state = {
      tenant_id       = "00000000-0000-0000-0000-00000000000a"
      subscription_id = "00000000-0000-0000-0000-00000000000b"
      client_ids      = { ws-a = "00000000-0000-0000-0000-00000000000c" }
    }
    workspaces = {
      ws-a = { state_locations = [{ backend = "azurerm", account = "stexample", container = "c", prefix = "ws-a/" }, { backend = "gcs", bucket = "state", prefix = "ws-a/" }] }
      ws-b = { state_locations = [{ backend = "gcs", bucket = "state", prefix = "ws-b/" }] }
    }
    trusted_github_repositories = []
    service_callers             = []
  }

  assert {
    condition     = jsondecode(module.workspace["ws-a"].runner_environment["SPECPLAN_AZURE_FEDERATION"]) == { tenant_id = "00000000-0000-0000-0000-00000000000a", client_id = "00000000-0000-0000-0000-00000000000c", subscription_id = "00000000-0000-0000-0000-00000000000b" }
    error_message = "ws-a's runner must get its Azure plan identity, by name only"
  }
  assert {
    condition     = !contains(keys(module.workspace["ws-b"].runner_environment), "SPECPLAN_AZURE_FEDERATION")
    error_message = "a workspace with no azurerm state gets no Azure settings"
  }
  assert {
    condition     = keys(output.crosscloud_inputs.workspaces) == ["ws-a"] && output.crosscloud_inputs.workspaces["ws-a"].state_locations == [{ account = "stexample", container = "c", prefix = "ws-a/" }]
    error_message = "crosscloud_inputs must list the workspaces with azurerm state and only their azurerm locations"
  }
}

# A state location's own subscription_id is a deploy/azure setting. Here every
# azurerm state account is in azure_state.subscription_id and nothing would
# read a location's own value, so it is refused, on either backend, rather
# than dropped.
run "a_state_location_subscription_id_is_refused" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { restrict_platform_storage = false }
    azure_state = {
      tenant_id       = "00000000-0000-0000-0000-00000000000a"
      subscription_id = "00000000-0000-0000-0000-00000000000b"
      client_ids      = { ws-a = "00000000-0000-0000-0000-00000000000c" }
    }
    workspaces = {
      ws-a = { state_locations = [{ backend = "azurerm", account = "stexample", container = "c", prefix = "ws-a/", subscription_id = "00000000-0000-0000-0000-00000000000d" }] }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

run "a_gcs_location_subscription_id_is_refused" {
  command = plan
  variables {
    workspaces = {
      ws-a = { state_locations = [{ backend = "gcs", bucket = "state", prefix = "ws-a/", subscription_id = "00000000-0000-0000-0000-00000000000d" }] }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

# An azurerm prefix is matched by string prefix, so "ws-a" would also cover
# "ws-a-old/": like a gcs prefix it must be empty or end in "/". Everything else
# here is valid (the run above), so only the prefix can be refused.
run "azurerm_prefix_must_end_in_slash" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { restrict_platform_storage = false }
    azure_state = {
      tenant_id       = "00000000-0000-0000-0000-00000000000a"
      subscription_id = "00000000-0000-0000-0000-00000000000b"
      client_ids      = { ws-a = "00000000-0000-0000-0000-00000000000c" }
    }
    workspaces = {
      ws-a = { state_locations = [{ backend = "azurerm", account = "stexample", container = "c", prefix = "ws-a" }] }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

# On the minimal profile runners reach Google APIs only, so every azurerm plan
# would fail: azure_state is refused there, with or without azurerm locations.
run "azure_state_is_refused_on_minimal" {
  command = plan
  variables {
    azure_state = {
      tenant_id       = "00000000-0000-0000-0000-00000000000a"
      subscription_id = "00000000-0000-0000-0000-00000000000b"
      client_ids      = { ws-a = "00000000-0000-0000-0000-00000000000c" }
    }
    workspaces = {
      ws-a = { state_locations = [{ backend = "azurerm", account = "stexample", container = "c", prefix = "ws-a/" }] }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

# A client ID for a workspace that does not exist, or has no azurerm state,
# would be ignored: refused.
run "client_ids_for_unknown_workspaces_are_refused" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { restrict_platform_storage = false }
    azure_state = {
      tenant_id       = "00000000-0000-0000-0000-00000000000a"
      subscription_id = "00000000-0000-0000-0000-00000000000b"
      client_ids      = { ws-a = "00000000-0000-0000-0000-00000000000c", ws-typo = "00000000-0000-0000-0000-00000000000d" }
    }
    workspaces = {
      ws-a = { state_locations = [{ backend = "azurerm", account = "stexample", container = "c", prefix = "ws-a/" }] }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

run "client_ids_for_gcs_only_workspaces_are_refused" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { restrict_platform_storage = false }
    azure_state = {
      tenant_id       = "00000000-0000-0000-0000-00000000000a"
      subscription_id = "00000000-0000-0000-0000-00000000000b"
      client_ids      = { ws-a = "00000000-0000-0000-0000-00000000000c", ws-b = "00000000-0000-0000-0000-00000000000d" }
    }
    workspaces = {
      ws-a = { state_locations = [{ backend = "azurerm", account = "stexample", container = "c", prefix = "ws-a/" }] }
      ws-b = { state_locations = [{ backend = "gcs", bucket = "state", prefix = "ws-b/" }] }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

# The Google ID token exchanged at Entra lasts one hour and the azurerm
# provider reads it once: a run with azurerm state may last 60 minutes at most.
run "azurerm_workspace_run_timeout_is_at_most_60_minutes" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { restrict_platform_storage = false }
    azure_state = {
      tenant_id       = "00000000-0000-0000-0000-00000000000a"
      subscription_id = "00000000-0000-0000-0000-00000000000b"
      client_ids      = { ws-a = "00000000-0000-0000-0000-00000000000c" }
    }
    workspaces = {
      ws-a = { state_locations = [{ backend = "azurerm", account = "stexample", container = "c", prefix = "ws-a/" }], run_timeout_minutes = 61 }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

run "azurerm_workspace_may_run_60_minutes_and_gcs_120" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { restrict_platform_storage = false }
    azure_state = {
      tenant_id       = "00000000-0000-0000-0000-00000000000a"
      subscription_id = "00000000-0000-0000-0000-00000000000b"
      client_ids      = { ws-a = "00000000-0000-0000-0000-00000000000c" }
    }
    workspaces = {
      ws-a = { state_locations = [{ backend = "azurerm", account = "stexample", container = "c", prefix = "ws-a/" }], run_timeout_minutes = 60 }
      ws-b = { state_locations = [{ backend = "gcs", bucket = "state", prefix = "ws-b/" }], run_timeout_minutes = 120 }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
}

# --- The platform bucket is never a state location --------------------------------------

# It is <name>-platform-<8 hex>; a runner with read access to any prefix of it
# would read other workspaces' runs (ws/) or every upload (content/).
run "platform_bucket_run_prefix_is_refused" {
  command = plan
  variables {
    workspaces = {
      ws-a = { state_locations = [{ backend = "gcs", bucket = "specplan-platform-0a1b2c3d", prefix = "ws/" }] }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

run "platform_bucket_upload_prefix_is_refused" {
  command = plan
  variables {
    workspaces = {
      ws-a = { state_locations = [{ backend = "gcs", bucket = "specplan-platform-0a1b2c3d", prefix = "content/" }] }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

run "whole_platform_bucket_is_refused_for_any_name" {
  command = plan
  variables {
    name = "acme-plans"
    workspaces = {
      ws-a = { state_locations = [{ backend = "gcs", bucket = "acme-plans-platform-ffff0000", prefix = "" }] }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

# Another deployment's naming, or a bucket that merely starts the same way, is
# not this platform's bucket.
run "other_buckets_named_like_it_are_accepted" {
  command = plan
  variables {
    workspaces = {
      ws-a = { state_locations = [{ backend = "gcs", bucket = "specplan-platform-state", prefix = "ws-a/" }] }
      ws-b = { state_locations = [{ backend = "gcs", bucket = "other-platform-0a1b2c3d", prefix = "ws-b/" }] }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
}

# --- read_scopes ----------------------------------------------------------------------

run "read_scopes_must_be_project_ids" {
  command = plan
  variables {
    workspaces = {
      ws-a = {
        state_locations = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
        read_scopes     = ["123456789012", "projects/example-project", "Example-Project", "ab"]
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

run "read_scopes_accept_project_ids" {
  command = plan
  variables {
    workspaces = {
      ws-a = {
        state_locations = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
        read_scopes     = ["example-project", "example.com:legacy-project"]
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  assert {
    condition     = length(local.bad_read_scopes) == 0
    error_message = "project IDs, plain and domain-scoped, are accepted"
  }
}

# --- Third-party credentials and run time limit ----------------------------------------

# A credential mapping may never hand the tools another cloud identity (or the
# way to find one): the runner plans as the workspace's identity only. Each
# prefix is refused on its own.
run "google_credential_variables_are_refused" {
  command = plan
  variables {
    workspaces = {
      ws-a = {
        state_locations         = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
        third_party_credentials = { GOOGLE_APPLICATION_CREDENTIALS = "sa-key" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

run "gcloud_variables_are_refused" {
  command = plan
  variables {
    workspaces = {
      ws-a = {
        state_locations         = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
        third_party_credentials = { CLOUDSDK_AUTH_ACCESS_TOKEN = "token" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

run "gce_variables_are_refused" {
  command = plan
  variables {
    workspaces = {
      ws-a = {
        state_locations         = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
        third_party_credentials = { GCE_METADATA_HOST = "metadata" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

run "arm_variables_are_refused" {
  command = plan
  variables {
    workspaces = {
      ws-a = {
        state_locations         = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
        third_party_credentials = { ARM_CLIENT_SECRET = "azure-secret" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

run "azure_variables_are_refused" {
  command = plan
  variables {
    workspaces = {
      ws-a = {
        state_locations         = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
        third_party_credentials = { AZURE_CLIENT_SECRET = "azure-secret" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

run "aws_variables_are_refused" {
  command = plan
  variables {
    workspaces = {
      ws-a = {
        state_locations         = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
        third_party_credentials = { AWS_SECRET_ACCESS_KEY = "aws-secret" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

# The rest of the cloud authentication variables the runner refuses
# (internal/runner/lockdown.go ForbiddenCredential): managed identity and
# metadata endpoints, gcloud key files, and CI token-request variables. Each
# would point a tool's cloud authentication somewhere other than the plan
# identity, so each is refused on its own.
run "msi_variables_are_refused" {
  command = plan
  variables {
    workspaces = {
      ws-a = {
        state_locations         = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
        third_party_credentials = { MSI_ENDPOINT = "cloud-credential" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

run "imds_variables_are_refused" {
  command = plan
  variables {
    workspaces = {
      ws-a = {
        state_locations         = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
        third_party_credentials = { IMDS_ENDPOINT = "cloud-credential" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

run "identity_variables_are_refused" {
  command = plan
  variables {
    workspaces = {
      ws-a = {
        state_locations         = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
        third_party_credentials = { IDENTITY_ENDPOINT = "cloud-credential" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

run "gcloud_keyfile_variables_are_refused" {
  command = plan
  variables {
    workspaces = {
      ws-a = {
        state_locations         = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
        third_party_credentials = { GCLOUD_KEYFILE_JSON = "cloud-credential" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

run "actions_id_token_variables_are_refused" {
  command = plan
  variables {
    workspaces = {
      ws-a = {
        state_locations         = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
        third_party_credentials = { ACTIONS_ID_TOKEN_REQUEST_TOKEN = "cloud-credential" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

run "system_oidc_variables_are_refused" {
  command = plan
  variables {
    workspaces = {
      ws-a = {
        state_locations         = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
        third_party_credentials = { SYSTEM_OIDCREQUESTURI = "cloud-credential" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

run "system_accesstoken_variables_are_refused" {
  command = plan
  variables {
    workspaces = {
      ws-a = {
        state_locations         = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
        third_party_credentials = { SYSTEM_ACCESSTOKEN = "cloud-credential" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

run "tf_var_names_in_any_case_are_accepted" {
  command = plan
  variables {
    workspaces = {
      ws-a = {
        state_locations         = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
        third_party_credentials = { TF_VAR_db_password = "db-password", TF_VAR_Api-Key = "api-key", DATADOG_API_KEY = "dd" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  # Accepted, with the plan-time warning below.
  expect_failures = [check.tf_var_credentials]
  assert {
    condition     = length(local.secret_ids) == 3
    error_message = "all three credentials get their secret"
  }
}

# A TF_VAR_ credential reaches the unit's code as a variable, which can carry a
# transformed copy past redaction into plan output: every developer of the
# workspace can read it. The root says so at plan time, naming each one.
run "tf_var_credentials_warn_at_plan_time" {
  command = plan
  variables {
    workspaces = {
      ws-a = {
        state_locations         = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
        third_party_credentials = { TF_VAR_atlas_key = "atlas", MONGODB_ATLAS_PUBLIC_KEY = "atlas-public" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [check.tf_var_credentials]
  assert {
    condition     = local.tf_var_credentials == tolist(["ws-a: TF_VAR_atlas_key"])
    error_message = "only the TF_VAR_ name is warned about: ${jsonencode(local.tf_var_credentials)}"
  }
}

# A provider's own environment variable never reaches HCL: no warning (a run
# whose check fails without expect_failures fails).
run "provider_environment_credentials_do_not_warn" {
  command = plan
  variables {
    workspaces = {
      ws-a = {
        state_locations         = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
        third_party_credentials = { MONGODB_ATLAS_PUBLIC_KEY = "atlas-public", DATADOG_API_KEY = "dd" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  assert {
    condition     = length(local.tf_var_credentials) == 0
    error_message = "no TF_VAR_ credential, no warning"
  }
}

run "variables_that_steer_the_tools_are_refused" {
  command = plan
  variables {
    workspaces = {
      ws-a = {
        state_locations         = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
        third_party_credentials = { TF_LOG = "a", HOME = "b", TF_CLI_ARGS_plan = "c", lower_case = "d", TF_VAR_ = "e" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

run "run_timeout_is_5_to_120_minutes" {
  command = plan
  variables {
    workspaces = {
      ws-a = { state_locations = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }], run_timeout_minutes = 121 }
      ws-b = { state_locations = [{ backend = "gcs", bucket = "state", prefix = "ws-b/" }], run_timeout_minutes = 4 }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.validation]
}

# --- 4e, item 8: login_config -----------------------------------------------------------

run "login_config_carries_the_catalog" {
  command = plan
  variables {
    catalog = { providers = ["hashicorp/google"], module_sources = ["github.com/example"] }
  }
  assert {
    condition = jsonencode(output.login_config.catalog) == jsonencode({
      data_http_hosts       = []
      data_source_allowlist = []
      env_allowlist         = []
      module_sources        = ["github.com/example"]
      providers             = ["hashicorp/google"]
    })
    error_message = "login_config.catalog is the approved catalog without egress_destinations"
  }
  assert {
    condition     = !contains(keys(output.login_config), "oauth_client_secret")
    error_message = "no secret key without oauth_client_secret"
  }
}

# --- The data source allowlist ----------------------------------------------------------
#
# The source check refuses data sources that return stored content or secrets
# unless the catalog's data_source_allowlist names the type. The API, every
# runner, and the CLI's local check must see the same list.

run "data_source_allowlist_is_empty_by_default" {
  command = plan
  assert {
    condition = (length(var.catalog.data_source_allowlist) == 0 &&
      length(jsondecode(module.platform.api_settings.SPECPLAN_CATALOG).data_source_allowlist) == 0 &&
    length(output.login_config.catalog.data_source_allowlist) == 0)
    error_message = "nothing is allowed unless the adopter names it"
  }
}

run "data_source_allowlist_reaches_the_api_runners_and_cli" {
  command = apply
  variables {
    catalog = { data_source_allowlist = ["google_storage_bucket_object_content"] }
  }
  assert {
    condition     = jsondecode(module.platform.api_settings.SPECPLAN_CATALOG).data_source_allowlist == ["google_storage_bucket_object_content"]
    error_message = "the API's SPECPLAN_CATALOG carries the allowlist"
  }
  assert {
    condition = alltrue([for ws in ["ws-a", "ws-b"] :
    jsondecode(module.workspace[ws].runner_environment["SPECPLAN_CATALOG"]).data_source_allowlist == ["google_storage_bucket_object_content"]])
    error_message = "every runner's SPECPLAN_CATALOG carries the allowlist"
  }
  assert {
    condition     = output.login_config.catalog.data_source_allowlist == tolist(["google_storage_bucket_object_content"])
    error_message = "login_config hands the CLI the same list for its local check"
  }
}

run "remote_state_cannot_be_allowed" {
  command = plan
  variables {
    catalog = { data_source_allowlist = ["google_storage_bucket_object_content", "terraform_remote_state"] }
  }
  expect_failures = [terraform_data.validation]
}

run "external_cannot_be_allowed" {
  command = plan
  variables {
    catalog = { data_source_allowlist = ["external"] }
  }
  expect_failures = [terraform_data.validation]
}

run "data_source_allowlist_names_types" {
  command = plan
  variables {
    catalog = { data_source_allowlist = ["Google_Secret_Manager_Secret_Version"] }
  }
  expect_failures = [terraform_data.validation]
}

# --- Labels (FR-056) ---------------------------------------------------------------------
#
# The root's labels (tags plus app and managed-by) reach every module, which
# assert them per resource type, and the root's own labelled type, the
# third-party credential secrets. The provider adds them as default_labels too.

run "every_module_and_secret_gets_the_labels" {
  command = plan
  variables {
    tags = { team = "platform" }
    workspaces = {
      ws-a = {
        state_locations         = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
        third_party_credentials = { DATADOG_API_KEY = "dd" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  assert {
    condition     = tomap(local.labels) == tomap({ app = "specplan", managed-by = "terraform", team = "platform" })
    error_message = "labels: ${jsonencode(local.labels)}"
  }
  assert {
    condition     = google_secret_manager_secret.third_party["dd"].labels == tomap(local.labels)
    error_message = "google_secret_manager_secret"
  }
  assert {
    condition     = module.platform.workspace_inputs.labels == tomap(local.labels)
    error_message = "the platform and, through workspace_inputs, every workspace get the root's labels"
  }
}

run "tags_cannot_replace_the_roots_labels" {
  command = plan
  variables {
    tags = { app = "other", managed-by = "hand" }
  }
  assert {
    condition     = local.labels["app"] == "specplan" && local.labels["managed-by"] == "terraform"
    error_message = "app and managed-by are always the root's"
  }
}

# --- The API's bounds and front end --------------------------------------------------------

run "api_is_bounded_to_five_instances_by_default" {
  command = plan
  assert {
    condition     = var.api_max_instances == 5 && module.platform.api_max_instances == 5
    error_message = "the API service scales to at most api_max_instances (5): ${module.platform.api_max_instances}"
  }
}

run "api_instance_bound_follows_the_setting" {
  command = plan
  variables {
    api_max_instances = 2
  }
  assert {
    condition     = module.platform.api_max_instances == 2
    error_message = "the service's max_instance_count is api_max_instances"
  }
}

# Cloud Run's front end is the one proxy in front of the API.
run "api_trusts_one_proxy_hop" {
  command = plan
  assert {
    condition     = module.platform.api_settings.SPECPLAN_TRUSTED_PROXY_HOPS == "1"
    error_message = "SPECPLAN_TRUSTED_PROXY_HOPS: ${module.platform.api_settings.SPECPLAN_TRUSTED_PROXY_HOPS}"
  }
}

run "oauth_client_secret_reaches_login_config" {
  command = plan
  variables {
    oauth_client_id     = "123456789012-abcdef.apps.googleusercontent.com"
    oauth_client_secret = "GOCSPX-example_secret-value"
  }
  assert {
    condition     = output.login_config.oauth_client_secret == "GOCSPX-example_secret-value" && output.login_config.sign_in == "oauth_pkce"
    error_message = "the Desktop client's secret is handed to the CLI with its client ID"
  }
}

run "oauth_client_secret_needs_the_client_id" {
  command = plan
  variables {
    oauth_client_secret = "GOCSPX-example_secret-value"
  }
  expect_failures = [terraform_data.validation]
}

# --- Image mirror (FR-054) -----------------------------------------------------------

run "image_mirror_serves_api_and_jobs" {
  command = apply
  variables {
    image_mirror = true
    images = {
      planapi = "ghcr.io/example/specplan/planapi@sha256:1111111111111111111111111111111111111111111111111111111111111111"
      runner  = "ghcr.io/example/specplan/runner@sha256:2222222222222222222222222222222222222222222222222222222222222222"
    }
  }
  assert {
    condition     = module.workspace["ws-a"].runner_environment != null && module.platform.images.runner == "us-central1-docker.pkg.dev/example-project/specplan-mirror-ghcr-io/example/specplan/runner@sha256:2222222222222222222222222222222222222222222222222222222222222222"
    error_message = "the runner image comes through the mirror, by the same digest"
  }
}

# Cloud Run can't pull from ghcr.io: refused at plan time without the mirror,
# rather than failing late in the apply.
run "images_cloud_run_cannot_pull_are_refused_without_the_mirror" {
  command = plan
  variables {
    images = {
      planapi = "ghcr.io/example/specplan/planapi@sha256:1111111111111111111111111111111111111111111111111111111111111111"
      runner  = "us-central1-docker.pkg.dev/example-project/specplan/runner@sha256:2222222222222222222222222222222222222222222222222222222222222222"
    }
  }
  expect_failures = [terraform_data.validation]
}

run "artifact_registry_gcr_and_docker_hub_images_need_no_mirror" {
  command = plan
  variables {
    images = {
      planapi = "europe-docker.pkg.dev/example-project/specplan/planapi@sha256:1111111111111111111111111111111111111111111111111111111111111111"
      runner  = "docker.io/example/runner@sha256:2222222222222222222222222222222222222222222222222222222222222222"
    }
  }
  assert {
    condition     = length(local.unpullable_images) == 0
    error_message = "Artifact Registry and Docker Hub are pulled directly"
  }
}

# --- Sign-in (allow_gcloud_sign_in) ------------------------------------------------

run "gcloud_tokens_are_accepted_by_default" {
  command = plan
  assert {
    condition     = jsonencode(local.issuers[0].audiences) == jsonencode(["32555940559.apps.googleusercontent.com", "https://specplan-api-123456789012.us-central1.run.app"])
    error_message = "gcloud's client and the API URL: ${jsonencode(local.issuers[0].audiences)}"
  }
  assert {
    condition     = module.platform.api_settings.SPECPLAN_GCP_ALLOW_GCLOUD_SIGNIN == "true"
    error_message = "the API is told gcloud sign-in is allowed"
  }
}

run "own_client_and_gcloud_both_accepted_unless_turned_off" {
  command = plan
  variables {
    oauth_client_id = "123456789012-abcdef.apps.googleusercontent.com"
  }
  assert {
    condition     = jsonencode(local.issuers[0].audiences) == jsonencode(["123456789012-abcdef.apps.googleusercontent.com", "32555940559.apps.googleusercontent.com", "https://specplan-api-123456789012.us-central1.run.app"])
    error_message = "audiences: ${jsonencode(local.issuers[0].audiences)}"
  }
}

run "gcloud_sign_in_off_accepts_only_the_own_client" {
  command = plan
  variables {
    oauth_client_id      = "123456789012-abcdef.apps.googleusercontent.com"
    allow_gcloud_sign_in = false
  }
  assert {
    condition     = !contains(local.issuers[0].audiences, "32555940559.apps.googleusercontent.com") && contains(local.issuers[0].audiences, "123456789012-abcdef.apps.googleusercontent.com")
    error_message = "with allow_gcloud_sign_in = false, gcloud's client is not a trusted audience"
  }
  assert {
    condition     = module.platform.api_settings.SPECPLAN_GCP_ALLOW_GCLOUD_SIGNIN == "false"
    error_message = "the API is told too (SPECPLAN_GCP_ALLOW_GCLOUD_SIGNIN)"
  }
}

run "gcloud_sign_in_off_needs_an_own_client" {
  command = plan
  variables {
    allow_gcloud_sign_in = false
  }
  expect_failures = [terraform_data.validation]
}

# --- Retention and logs ---------------------------------------------------------------

run "audit_logs_are_kept_a_year_by_default" {
  command = plan
  assert {
    condition     = module.platform.logs.audit.retention_days == 365 && module.platform.api_settings.SPECPLAN_RETENTION_AUDIT_DAYS == "365"
    error_message = "audit lines are kept a year by default, and the API prunes audit records after the same"
  }
  assert {
    condition     = length(module.platform.logs.exclusions) == 1
    error_message = "the API's request logs are kept out of _Default by default"
  }
}

run "audit_days_outside_the_shared_range_are_refused" {
  command = plan
  variables {
    retention = { audit_days = 3650 }
  }
  expect_failures = [var.retention]
}

# time_sleep waits for IAM propagation; mocked, it returns at once.
mock_provider "time" {}

# The platform module's hardening settings, labels, and destroy protection,
# offline with mocked providers. Each assertion pins one setting, so changing
# that setting in main.tf, network.tf, or logging.tf fails `make tf-test`.

mock_provider "google" {
  mock_data "google_project" {
    defaults = { number = "123456789012" }
  }
  mock_resource "google_service_account" {
    defaults = {
      email  = "specplan-api@example-project.iam.gserviceaccount.com"
      member = "serviceAccount:specplan-api@example-project.iam.gserviceaccount.com"
    }
  }
  mock_resource "google_artifact_registry_repository" {
    defaults = { registry_uri = "us-central1-docker.pkg.dev/example-project/specplan-mirror-ghcr-io" }
  }
}

mock_provider "random" {}
mock_provider "time" {}

variables {
  project_id = "example-project"
  region     = "us-central1"
  name       = "specplan"
  profile    = "minimal"
  labels     = { app = "specplan", managed-by = "terraform", team = "platform" }
  images = {
    planapi = "us-central1-docker.pkg.dev/example-project/r/planapi@sha256:1111111111111111111111111111111111111111111111111111111111111111"
    runner  = "us-central1-docker.pkg.dev/example-project/r/runner@sha256:2222222222222222222222222222222222222222222222222222222222222222"
  }
  admins  = []
  issuers = [{ issuer = "https://accounts.google.com", audiences = ["x"], kind = "google" }]
  catalog = { providers = [], module_sources = [], data_http_hosts = [], env_allowlist = [], egress_destinations = [] }
  rate_limits = {
    requests_per_minute                  = 120
    max_concurrent_runs                  = 10
    service_max_concurrent_per_workspace = 3
  }
  retention         = { output_days = 30, audit_days = 365 }
  api_max_instances = 5
}

# --- Hardening (FR-052 to FR-056) ----------------------------------------------

run "platform_bucket_accepts_identity_based_access_only" {
  command = apply
  assert {
    condition     = google_storage_bucket.platform.public_access_prevention == "enforced"
    error_message = "public access prevention is enforced on the platform bucket"
  }
  assert {
    condition     = google_storage_bucket.platform.uniform_bucket_level_access == true
    error_message = "uniform bucket-level access: no object ACL can grant what IAM does not show"
  }
  # Project viewers would otherwise read every run's inputs and output.
  assert {
    condition = (google_storage_bucket_iam_binding.legacy_bucket_reader.members == toset(["serviceAccount:specplan-api@example-project.iam.gserviceaccount.com"]) &&
    google_storage_bucket_iam_binding.legacy_object_reader.members == toset(["serviceAccount:specplan-api@example-project.iam.gserviceaccount.com"]))
    error_message = "the legacy reader roles hold the API only, not projectViewer"
  }
}

# --- Grants: the complete set -----------------------------------------------------
#
# The API's identity holds two grants, and the sweep trigger's identity none.
# The first run reads the module's own .tf files, so a grant added in a new
# resource fails until it is listed here; the second pins each grant.

run "the_module_declares_these_grants_and_no_others" {
  command = plan
  assert {
    condition = toset(flatten([for f in fileset(path.module, "*.tf") : [
      for m in regexall("(?m)^\\s*resource\\s+\"([^\"]+)\"\\s+\"([^\"]+)\"", file("${path.module}/${f}")) :
      "${m[0]}.${m[1]}" if can(regex("iam|acl|access_control", m[0]))
      ]])) == toset([
      # The API's identity: its records database, and the platform bucket's objects.
      "google_project_iam_member.api_records",
      "google_storage_bucket_iam_member.api_objects",
      # The platform bucket's legacy reader roles, with the API as only member.
      "google_storage_bucket_iam_binding.legacy_bucket_reader",
      "google_storage_bucket_iam_binding.legacy_object_reader",
      # Not grants: Editor taken from the default compute service account, and
      # the Data Access audit log settings.
      "google_project_iam_member_remove.default_compute_editor",
      "google_project_iam_audit_config.data_access",
    ])
    error_message = "modules/gcp-platform declares a resource that grants access (an IAM member, binding, policy, custom role, or ACL) that this test does not list, or one listed here is gone. The API's identity holds roles/datastore.user on its own database and roles/storage.objectUser on the platform bucket, and the sweep trigger's identity holds nothing. If the new grant is intended, add it here and pin it in the next run. Declared: ${join(", ", sort(flatten([for f in fileset(path.module, "*.tf") : [for m in regexall("(?m)^\\s*resource\\s+\"([^\"]+)\"\\s+\"([^\"]+)\"", file("${path.module}/${f}")) : "${m[0]}.${m[1]}" if can(regex("iam|acl|access_control", m[0]))]])))}"
  }
  assert {
    condition = length(flatten([for f in fileset(path.module, "*.tf") :
    regexall("(?m)^\\s*module\\s+\"([^\"]+)\"", file("${path.module}/${f}"))])) == 0 && length(fileset(path.module, "*.tf.json")) == 0
    error_message = "modules/gcp-platform calls a module or has a .tf.json file: a grant made there is one the scan above does not read."
  }
}

run "the_api_identity_holds_exactly_two_roles" {
  command = apply
  assert {
    condition = (google_project_iam_member.api_records.role == "roles/datastore.user" &&
      google_project_iam_member.api_records.project == "example-project" &&
    google_project_iam_member.api_records.member == google_service_account.api.member)
    error_message = "the API reads and writes records as roles/datastore.user, and holds no other project role"
  }
  assert {
    condition = (one(google_project_iam_member.api_records.condition).expression == "resource.name == \"${google_firestore_database.records.id}\"" &&
    one(google_project_iam_member.api_records.condition).title == "specplan-records-only")
    error_message = "the API's Firestore role is conditioned on its own database: ${one(google_project_iam_member.api_records.condition).expression}"
  }
  assert {
    condition = (google_storage_bucket_iam_member.api_objects.role == "roles/storage.objectUser" &&
      google_storage_bucket_iam_member.api_objects.bucket == google_storage_bucket.platform.name &&
      google_storage_bucket_iam_member.api_objects.member == google_service_account.api.member &&
    length(google_storage_bucket_iam_member.api_objects.condition) == 0)
    error_message = "the API holds exactly roles/storage.objectUser on the platform bucket (objects only: no bucket settings, no IAM changes), not ${google_storage_bucket_iam_member.api_objects.role}"
  }
  assert {
    condition = (google_storage_bucket_iam_binding.legacy_bucket_reader.role == "roles/storage.legacyBucketReader" &&
      google_storage_bucket_iam_binding.legacy_object_reader.role == "roles/storage.legacyObjectReader" &&
      google_storage_bucket_iam_binding.legacy_bucket_reader.bucket == google_storage_bucket.platform.name &&
    google_storage_bucket_iam_binding.legacy_object_reader.bucket == google_storage_bucket.platform.name)
    error_message = "the two authoritative bindings are the platform bucket's legacy reader roles, and no other role"
  }
  assert {
    condition = (one(google_project_iam_member_remove.default_compute_editor).role == "roles/editor" &&
    one(google_project_iam_member_remove.default_compute_editor).member == "serviceAccount:123456789012-compute@developer.gserviceaccount.com")
    error_message = "the removal takes roles/editor from the default compute service account, and nothing from anyone else"
  }
}

# The evidence that callers never read state or secrets (FR-051): admin reads,
# data reads, and data writes, for storage, secrets, and the record store, with
# no exempted member.
run "data_access_audit_logs_cover_every_read_and_write" {
  command = plan
  assert {
    condition     = toset(keys(google_project_iam_audit_config.data_access)) == toset(["storage.googleapis.com", "secretmanager.googleapis.com", "datastore.googleapis.com"])
    error_message = "audit configs for Cloud Storage, Secret Manager, and Firestore (configured as datastore.googleapis.com)"
  }
  assert {
    condition = alltrue([for c in google_project_iam_audit_config.data_access :
    toset([for l in c.audit_log_config : l.log_type]) == toset(["ADMIN_READ", "DATA_READ", "DATA_WRITE"])])
    error_message = "each service logs ADMIN_READ, DATA_READ, and DATA_WRITE"
  }
  assert {
    condition = alltrue([for c in google_project_iam_audit_config.data_access :
    alltrue([for l in c.audit_log_config : length(coalesce(l.exempted_members, [])) == 0])])
    error_message = "no identity is exempted from the Data Access logs"
  }
}

run "runner_network_is_custom_with_no_automatic_subnets" {
  command = plan
  assert {
    condition     = google_compute_network.runner.auto_create_subnetworks == false
    error_message = "the runner VPC has no automatic subnets: only the subnets the platform creates, with their firewall rules"
  }
  assert {
    condition     = google_compute_subnetwork.runner.private_ip_google_access == true && google_compute_subnetwork.runner.network == google_compute_network.runner.id
    error_message = "the runner subnet is in the platform's VPC, with Private Google Access"
  }
  assert {
    condition = (one(google_compute_firewall.allow_google_apis.allow).protocol == "tcp" &&
      one(google_compute_firewall.allow_google_apis.allow).ports == tolist(["443"]) &&
    google_compute_firewall.allow_google_apis.destination_ranges == toset(["199.36.153.8/30"]))
    error_message = "runners may open TCP 443 to private.googleapis.com only"
  }
}

run "api_is_bounded" {
  command = plan
  variables {
    api_max_instances = 3
  }
  assert {
    condition = (one(one(google_cloud_run_v2_service.api.template).scaling).max_instance_count == 3 &&
    one(one(google_cloud_run_v2_service.api.template).scaling).min_instance_count == 0)
    error_message = "the API scales from 0 to api_max_instances"
  }
  assert {
    condition     = output.api_max_instances == 3
    error_message = "the api_max_instances output reads the service"
  }
}

# SPECPLAN_TRUSTED_PROXY_HOPS: Cloud Run's front end, and nothing else, is in
# front of the API on both profiles (docs/decisions.md).
run "api_trusts_cloud_runs_front_end_only" {
  command = plan
  assert {
    condition     = output.api_settings.SPECPLAN_TRUSTED_PROXY_HOPS == "1" && google_cloud_run_v2_service.api.ingress == "INGRESS_TRAFFIC_ALL"
    error_message = "one hop: requests reach the run.app URL through Cloud Run's front end only"
  }
  assert {
    condition     = one([for e in one(one(google_cloud_run_v2_service.api.template).containers).env : e.value if e.name == "SPECPLAN_TRUSTED_PROXY_HOPS"]) == "1"
    error_message = "the service's environment carries the setting"
  }
}

run "api_trusts_one_hop_on_the_hardened_profile_too" {
  command = plan
  variables {
    profile = "hardened"
    hardened = {
      api_network_interface = {
        network    = "projects/example-project/global/networks/specplan-vpc"
        subnetwork = "projects/example-project/regions/us-central1/subnetworks/specplan-api"
        tags       = ["specplan-api"]
      }
    }
  }
  assert {
    condition     = output.api_settings.SPECPLAN_TRUSTED_PROXY_HOPS == "1"
    error_message = "the egress proxy carries the API's outbound traffic, never a request to it"
  }
}

# The catalog reaches the API whole, with the data source allowlist; it reaches
# runners through workspace_inputs (modules/gcp-workspace).
run "catalog_carries_the_data_source_allowlist" {
  command = plan
  variables {
    catalog = { providers = [], module_sources = [], data_http_hosts = [], env_allowlist = [], egress_destinations = [], data_source_allowlist = ["google_kms_secret"] }
  }
  assert {
    condition     = jsondecode(output.api_settings.SPECPLAN_CATALOG).data_source_allowlist == ["google_kms_secret"]
    error_message = "the API's SPECPLAN_CATALOG carries the allowlist"
  }
  assert {
    condition     = output.workspace_inputs.catalog.data_source_allowlist == tolist(["google_kms_secret"])
    error_message = "the runners get the same catalog"
  }
}

run "catalog_data_source_allowlist_defaults_to_empty" {
  command = plan
  assert {
    condition     = length(jsondecode(output.api_settings.SPECPLAN_CATALOG).data_source_allowlist) == 0
    error_message = "an empty allowlist when the caller leaves it out"
  }
}

# --- Labels (FR-056) -------------------------------------------------------------
#
# Every resource type here that takes labels carries the module's labels. The
# types that cannot carry labels are listed in the README.

run "every_labelled_resource_type_carries_the_labels" {
  command = plan
  variables {
    image_mirror = true
    images = {
      planapi = "ghcr.io/example/specplan/planapi@sha256:1111111111111111111111111111111111111111111111111111111111111111"
      runner  = "ghcr.io/example/specplan/runner@sha256:2222222222222222222222222222222222222222222222222222222222222222"
    }
  }
  assert {
    condition     = google_storage_bucket.platform.labels == tomap(var.labels)
    error_message = "google_storage_bucket"
  }
  assert {
    condition     = google_cloud_run_v2_service.api.labels == tomap(var.labels) && one(google_cloud_run_v2_service.api.template).labels == tomap(var.labels)
    error_message = "google_cloud_run_v2_service and its revisions"
  }
  assert {
    condition     = google_dns_managed_zone.googleapis.labels == tomap(var.labels)
    error_message = "google_dns_managed_zone"
  }
  assert {
    condition     = alltrue([for r in google_artifact_registry_repository.mirror : r.labels == tomap(var.labels)]) && length(google_artifact_registry_repository.mirror) == 1
    error_message = "google_artifact_registry_repository"
  }
  assert {
    condition     = output.workspace_inputs.labels == tomap(var.labels)
    error_message = "the workspaces get the same labels"
  }
}

# --- Destroy (audit data on the hardened profile) -----------------------------------

run "minimal_destroy_removes_everything" {
  command = plan
  assert {
    condition     = google_firestore_database.records.delete_protection_state == "DELETE_PROTECTION_DISABLED" && google_firestore_database.records.deletion_policy == "DELETE"
    error_message = "the record store can be deleted"
  }
  assert {
    condition     = google_storage_bucket.platform.force_destroy == true
    error_message = "destroy empties the platform bucket"
  }
  assert {
    condition     = google_logging_project_bucket_config.audit.deletion_policy == "DELETE" && google_logging_project_bucket_config.audit.locked != true
    error_message = "the audit log bucket can be deleted, and is not locked"
  }
  assert {
    condition     = length(terraform_data.audit_protection) == 0
    error_message = "minimal: no marker refuses destroy"
  }
}

run "protected_audit_data_survives_destroy" {
  command = plan
  variables {
    protect_audit_data = true
  }
  assert {
    condition     = google_firestore_database.records.delete_protection_state == "DELETE_PROTECTION_ENABLED"
    error_message = "Google refuses to delete the record store"
  }
  assert {
    # DELETE, not ABANDON: once protection is turned off, destroy removes the
    # database instead of leaving it under a name the next apply needs.
    condition     = google_firestore_database.records.deletion_policy == "DELETE"
    error_message = "deletion_policy stays DELETE"
  }
  assert {
    condition     = google_storage_bucket.platform.force_destroy == false
    error_message = "destroy does not delete run inputs and output"
  }
  assert {
    condition     = google_logging_project_bucket_config.audit.deletion_policy == "PREVENT"
    error_message = "the provider refuses to delete the audit log copy"
  }
  assert {
    condition     = google_logging_project_bucket_config.audit.locked != true
    error_message = "not locked: a lock can never be undone (docs/decisions.md)"
  }
  # Plan only: the marker has prevent_destroy, which would also refuse the
  # test's own cleanup. prevent_destroy refuses, at plan time, any plan that
  # deletes the marker, so a destroy deletes nothing (audit_protection.tf); a
  # replaced protected resource replaces the marker, so that is refused too.
  assert {
    condition     = length(terraform_data.audit_protection) == 1
    error_message = "a marker with prevent_destroy refuses destroy at plan time"
  }
  # prevent_destroy is not in a plan, and neither tool's test command can
  # expect the refusal it causes: plan_options takes mode = normal or
  # refresh-only (no destroy), expect_failures does not catch the error a plan
  # that removes the marker raises, and a test that applied the marker could
  # not clean up after itself. So the
  # setting is read from the source: the marker's lifecycle block holds
  # prevent_destroy = true and nothing else.
  assert {
    condition = length(regexall(
      "resource \"terraform_data\" \"audit_protection\" \\{[^}]*triggers_replace = \\{[^}]*\\}\\s*lifecycle \\{\\s*prevent_destroy\\s*=\\s*true\\s*\\}\\s*\\}",
    file("${path.module}/audit_protection.tf"))) == 1
    error_message = "terraform_data.audit_protection in audit_protection.tf must keep lifecycle { prevent_destroy = true }: without it nothing refuses a destroy at plan time, and a destroy deletes everything but the three protected resources."
  }
  assert {
    condition = (
      toset(keys(terraform_data.audit_protection[0].triggers_replace)) == toset(["records", "bucket", "audit_logs"]) &&
      terraform_data.audit_protection[0].triggers_replace.records == google_firestore_database.records.id &&
      terraform_data.audit_protection[0].triggers_replace.bucket == google_storage_bucket.platform.id &&
      terraform_data.audit_protection[0].triggers_replace.audit_logs == google_logging_project_bucket_config.audit.id
    )
    error_message = "the marker is replaced, and so refused, with any of the three protected resources"
  }
}

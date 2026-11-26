# Platform resources shared by every workspace: APIs, Firestore, the platform
# bucket, the network, and the Plan API service with its identity.
#
# Hardening (FR-052–FR-056): uniform bucket-level access, public access prevention,
# lifecycle retention, no convenience members on the bucket, Data Access audit logs
# for Cloud Storage and Secret Manager, a custom VPC that denies other egress
# (with VPC Flow Logs on the runner subnet), a bounded API, images by digest,
# and labels on everything that takes them.

data "google_project" "this" {
  project_id = var.project_id
}

locals {
  # The platform bucket's IP filter on the hardened profile, or null.
  storage_ip_filter = try(var.hardened.storage_ip_filter, null) == null ? null : {
    vpc_ranges   = distinct(concat([var.subnet_cidr], var.hardened.storage_ip_filter.vpc_ranges))
    public_cidrs = var.hardened.storage_ip_filter.public_cidrs
  }
  database_id = var.firestore_database != "" ? var.firestore_database : "${var.name}-records"
  # Services whose Data Access audit logs the platform turns on (FR-051); see
  # google_project_iam_audit_config.data_access.
  data_access_log_services = ["storage.googleapis.com", "secretmanager.googleapis.com", "datastore.googleapis.com"]
  api_name                 = "${var.name}-api"
  # Cloud Run's deterministic URL, known before the service exists.
  api_url = "https://${local.api_name}-${data.google_project.this.number}.${var.region}.run.app"

  services = toset(concat([
    "cloudresourcemanager.googleapis.com",
    "cloudscheduler.googleapis.com",
    "compute.googleapis.com",
    "dns.googleapis.com",
    "firestore.googleapis.com",
    "iam.googleapis.com",
    "iamcredentials.googleapis.com",
    "logging.googleapis.com",
    "run.googleapis.com",
    "secretmanager.googleapis.com",
    "storage.googleapis.com",
    ],
    # The warm runners' offers (modules/gcp-workspace, warm.tf), only when
    # some workspace has one.
    length(var.warm_workspaces) > 0 ? ["pubsub.googleapis.com"] : [],
  ))
}

resource "google_project_service" "this" {
  for_each = local.services
  project  = var.project_id
  service  = each.key
  # Turning APIs off on destroy would break anything else in the project that
  # uses them; enabled APIs cost nothing.
  disable_on_destroy = false
}

# Enabling Cloud Run (through Compute Engine) creates the default compute service
# account with roles/editor on the project (docs/spikes/gcp-job-exec.md). Nothing
# in the platform runs as it, so the grant is removed. The removal is not undone
# on destroy. (google_project_default_service_accounts found no accounts to
# deprivilege in a real project, so the binding is removed directly.)
resource "google_project_iam_member_remove" "default_compute_editor" {
  count      = var.deprivilege_default_service_accounts ? 1 : 0
  project    = var.project_id
  role       = "roles/editor"
  member     = "serviceAccount:${data.google_project.this.number}-compute@developer.gserviceaccount.com"
  depends_on = [google_project_service.this]
}

# ---------------------------------------------------------------- records

# Workspaces, assignments, runs, and audit records. With protect_audit_data
# (the hardened profile) Google refuses to delete the database, from Terraform
# or anywhere else, until delete protection is turned off; deletion_policy
# stays DELETE so that, once it is off, destroy removes the database instead
# of abandoning it under a name the next apply would collide with.
resource "google_firestore_database" "records" {
  project                     = var.project_id
  name                        = local.database_id
  location_id                 = var.region
  type                        = "FIRESTORE_NATIVE"
  app_engine_integration_mode = "DISABLED"
  deletion_policy             = "DELETE"
  delete_protection_state     = var.protect_audit_data ? "DELETE_PROTECTION_ENABLED" : "DELETE_PROTECTION_DISABLED"
  depends_on                  = [google_project_service.this]
}

# ---------------------------------------------------------------- platform bucket

resource "random_id" "bucket" {
  byte_length = 4
}

resource "google_storage_bucket" "platform" {
  project                     = var.project_id
  name                        = "${var.name}-platform-${random_id.bucket.hex}"
  location                    = upper(var.region)
  storage_class               = "STANDARD"
  uniform_bucket_level_access = true
  public_access_prevention    = "enforced"
  # The platform owns every object in this bucket. On minimal, destroy removes
  # them; with protect_audit_data (hardened), destroy fails while run inputs or
  # output remain (the lifecycle rule below empties it after output_days).
  force_destroy = !var.protect_audit_data
  labels        = var.labels

  # Deleted objects are gone at once, so destroy leaves nothing behind and no
  # hidden storage charge accrues.
  soft_delete_policy {
    retention_duration_seconds = 0
  }

  lifecycle_rule {
    condition {
      age            = var.retention.output_days
      matches_prefix = ["ws/", "content/"]
    }
    action {
      type = "Delete"
    }
  }

  # Hardened profile: requests are accepted only from the platform's network
  # (the runner and API subnets) and the listed public ranges, whatever IAM
  # allows. Setting it needs storage.buckets.setIpFilter, which roles/owner
  # does not include (docs/spikes/gcp-hardened.md).
  dynamic "ip_filter" {
    for_each = local.storage_ip_filter == null ? [] : [local.storage_ip_filter]
    content {
      mode                           = "Enabled"
      allow_all_service_agent_access = false
      allow_cross_org_vpcs           = false
      public_network_source {
        allowed_ip_cidr_ranges = ip_filter.value.public_cidrs
      }
      vpc_network_sources {
        network                = google_compute_network.runner.id
        allowed_ip_cidr_ranges = ip_filter.value.vpc_ranges
      }
    }
  }

  depends_on = [google_project_service.this]
}

# A new bucket grants object read to projectViewer and object ownership to
# projectEditor and projectOwner. Project viewers must not read run inputs or
# output (docs/spikes/gcp-readonly-plan.md), so the reader roles are made
# authoritative with only the API as a member.
#
# The two legacy owner roles (roles/storage.legacyBucketOwner and
# legacyObjectOwner, held by projectEditor and projectOwner) are left as Google
# creates them. roles/owner itself has no storage.objects.*,
# storage.managedFolders.* or storage.buckets.get, update, getIamPolicy or
# setIamPolicy permission (Google's "IAM roles for Cloud Storage", basic
# roles): a deployer who is project Owner and nothing more reaches the bucket's
# policy, its managed folders and its objects (the plan policy archive, and
# emptying the bucket on destroy) only through those two bindings. Emptying
# them would lock the deployer out of the bucket this module manages. So the
# project's Owners and Editors can read run inputs and output; the module takes
# Editor from the default compute service account above, and the Data Access
# logs below record every read.
resource "google_storage_bucket_iam_binding" "legacy_bucket_reader" {
  bucket  = google_storage_bucket.platform.name
  role    = "roles/storage.legacyBucketReader"
  members = [google_service_account.api.member]
}

resource "google_storage_bucket_iam_binding" "legacy_object_reader" {
  bucket  = google_storage_bucket.platform.name
  role    = "roles/storage.legacyObjectReader"
  members = [google_service_account.api.member]
}

# ---------------------------------------------------------------- access logging (FR-051)

# Cloud Storage (platform and state buckets), Secret Manager, and the record
# store, as on Azure, where the records table's access is logged with the rest
# of platform storage. Firestore's Data Access logs are configured under
# datastore.googleapis.com, which covers Firestore in Native mode too (its
# entries carry serviceName firestore.googleapis.com). Google refuses an audit
# config for firestore.googleapis.com itself ("does not support service level
# configuration"), so naming it fails the apply.
resource "google_project_iam_audit_config" "data_access" {
  for_each = toset(local.data_access_log_services)
  project  = var.project_id
  service  = each.key
  audit_log_config {
    log_type = "ADMIN_READ"
  }
  audit_log_config {
    log_type = "DATA_READ"
  }
  audit_log_config {
    log_type = "DATA_WRITE"
  }
}

# ---------------------------------------------------------------- Plan API

resource "google_service_account" "api" {
  project      = var.project_id
  account_id   = local.api_name
  display_name = "${var.name} Plan API"
  description  = "Plan API identity. Reads and writes records, all platform blobs, and starts workspace jobs. No key."
  depends_on   = [google_project_service.this]
}

# Firestore access is per database; the condition keeps the API to this one.
resource "google_project_iam_member" "api_records" {
  project = var.project_id
  role    = "roles/datastore.user"
  member  = google_service_account.api.member
  condition {
    title      = "${var.name}-records-only"
    expression = "resource.name == \"${google_firestore_database.records.id}\""
  }
}

# objectUser: create, read, list, replace, and delete objects; no IAM changes.
resource "google_storage_bucket_iam_member" "api_objects" {
  bucket = google_storage_bucket.platform.name
  role   = "roles/storage.objectUser"
  member = google_service_account.api.member
}

locals {
  stores_api = merge({
    records  = google_firestore_database.records.id
    blobs    = google_storage_bucket.platform.name
    secrets  = "projects/${var.project_id}"
    dispatch = "projects/${var.project_id}/locations/${var.region}/jobs/${var.name}-ws-{workspace}"
    },
    # The warm runners (internal/cloud/gcp, warm.go): where the API offers a
    # warm workspace's runs, and which workspaces have one. Absent when none
    # does, so the API's settings are then unchanged.
    length(var.warm_workspaces) == 0 ? {} : {
      warm_topics     = "projects/${var.project_id}/topics/${var.name}-ws-{workspace}-warm"
      warm_workspaces = join(",", sort(var.warm_workspaces))
  })
  api_env = {
    SPECPLAN_HOST                     = "gcp"
    SPECPLAN_PROFILE                  = var.profile
    SPECPLAN_STORES                   = jsonencode(local.stores_api)
    SPECPLAN_CATALOG                  = jsonencode(var.catalog)
    SPECPLAN_ISSUERS                  = jsonencode(var.issuers)
    SPECPLAN_ADMINS                   = join(",", var.admins)
    SPECPLAN_AGENT_CLIENT_IDS         = join(",", var.agent_client_ids)
    SPECPLAN_PUBLIC_URL               = local.api_url
    SPECPLAN_RATE_REQUESTS_PER_MINUTE = tostring(var.rate_limits.requests_per_minute)
    SPECPLAN_RATE_MAX_CONCURRENT_RUNS = tostring(var.rate_limits.max_concurrent_runs)
    # internal/config Limits.ServiceMaxConcurrentPerWorkspace.
    SPECPLAN_SERVICE_MAX_CONCURRENT_PER_WORKSPACE = tostring(var.rate_limits.service_max_concurrent_per_workspace)
    SPECPLAN_RETENTION_OUTPUT_DAYS                = tostring(var.retention.output_days)
    SPECPLAN_RETENTION_AUDIT_DAYS                 = tostring(var.retention.audit_days)
    # Whether developers' gcloud identity tokens are accepted (deploy/gcp
    # allow_gcloud_sign_in; the API enforces it).
    SPECPLAN_GCP_ALLOW_GCLOUD_SIGNIN = tostring(var.allow_gcloud_sign_in)
    # The sweep trigger's identity (sweep.tf), the only caller besides admins
    # that may start a sweep.
    SPECPLAN_SWEEP_PRINCIPALS = "google:${lower(google_service_account.sweeper.email)}"
    # Proxies in front of the API that append to X-Forwarded-For; the
    # per-address limit keys on the entry this many from the right.
    SPECPLAN_TRUSTED_PROXY_HOPS = tostring(local.trusted_proxy_hops)
  }

  # One on both profiles: requests reach the service through Cloud Run's own
  # front end and nothing else (ingress INGRESS_TRAFFIC_ALL on the run.app
  # URL, no load balancer). The hardened profile changes only the API's
  # outbound path (vpc_access, through the egress proxy), which never carries
  # a request to the API. Google does not document how Cloud Run writes
  # X-Forwarded-For; that it appends exactly one entry, the client's address,
  # rests on a live check that has not yet run (docs/decisions.md).
  trusted_proxy_hops = 1
}

# IAM grants take a minute or two to apply everywhere. Started at once, the API
# answered 500 for that long after a fresh apply (Firestore PermissionDenied
# while loading assignments), and not on every instance alike. The service is
# created only after this wait, so the first request it answers already has its
# grants; replacing a grant replaces the wait.
resource "time_sleep" "api_grants" {
  create_duration = "${var.iam_propagation_seconds}s"
  triggers = {
    records       = google_project_iam_member.api_records.id
    objects       = google_storage_bucket_iam_member.api_objects.id
    bucket_reader = google_storage_bucket_iam_binding.legacy_bucket_reader.id
    object_reader = google_storage_bucket_iam_binding.legacy_object_reader.id
  }
}

resource "google_cloud_run_v2_service" "api" {
  project             = var.project_id
  name                = local.api_name
  location            = var.region
  ingress             = "INGRESS_TRAFFIC_ALL"
  deletion_protection = false
  # The API authenticates every request itself against the trusted issuers
  # (research.md R12); Cloud Run's IAM check would reject GitHub and Entra tokens.
  invoker_iam_disabled = true
  labels               = var.labels

  template {
    service_account                  = google_service_account.api.email
    timeout                          = "3600s"
    max_instance_request_concurrency = 80
    labels                           = var.labels
    scaling {
      min_instance_count = 0
      max_instance_count = var.api_max_instances
    }
    # Hardened profile: all of the API's traffic goes into the platform's
    # network, so it reaches platform storage from there, Google APIs through
    # private.googleapis.com, and its token issuers through the egress proxy
    # (modules/gcp-hardened).
    dynamic "vpc_access" {
      for_each = var.hardened == null ? [] : [var.hardened.api_network_interface]
      content {
        egress = "ALL_TRAFFIC"
        network_interfaces {
          network    = vpc_access.value.network
          subnetwork = vpc_access.value.subnetwork
          tags       = vpc_access.value.tags
        }
      }
    }
    containers {
      image = local.images.planapi
      ports {
        container_port = 8080
      }
      resources {
        limits = {
          cpu    = "1"
          memory = "512Mi"
        }
        cpu_idle          = true
        startup_cpu_boost = true
      }
      dynamic "env" {
        for_each = local.api_env
        content {
          name  = env.key
          value = env.value
        }
      }
    }
  }

  depends_on = [time_sleep.api_grants]
}

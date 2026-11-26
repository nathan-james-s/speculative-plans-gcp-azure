# The workspace's warm runner (FR-059; contracts/runner.md, "Warm mode";
# contracts/cloud-interfaces.md, "Warm runner"), only when warm_runner is on.
#
# One instance of the runner image waits in a Cloud Run worker pool, under this
# workspace's own service account and on its job's network path (the same
# subnet, network tag and egress setting, so the same firewall rules, private
# Google APIs path and, on the hardened profile, the same proxy route). After
# RunJob has accepted a run's execution, the API publishes the run to this
# workspace's topic; the instance pulls it from its own subscription, claims
# the run, executes it, and exits, and Cloud Run starts a new instance in its
# place. The job is still started for every run and claims it too, so it runs
# whatever the instance does not take.
#
# Grants, both on one resource only:
#   - the API: roles/pubsub.publisher on this workspace's topic;
#   - the plan identity: roles/pubsub.subscriber on this workspace's
#     subscription (pull and acknowledge).
# The API has no role on the worker pool, and no one but the deployer can
# change it. The plan identity holds nothing on the topic: it can't offer a run.
#
# The worker pool has a fixed charge for as long as it exists: one instance
# with the job's CPU and memory, all the time (docs/cost.md).

locals {
  # Worker pool names are 1-49 characters, shared with nothing else here
  # ("-wp-" keeps them apart from the API service and the jobs). Long names
  # keep a readable start and a hash so they stay unique, as the service
  # account ID does.
  warm_pool_name = length("${local.p.name}-wp-${local.ws}") <= 49 ? "${local.p.name}-wp-${local.ws}" : format("%s-wp-%s-%s",
  local.p.name, substr(local.ws, 0, 20), substr(sha1(local.ws), 0, 6))
  warm_topic = "${local.name}-warm"
}

resource "google_pubsub_topic" "warm" {
  count   = var.warm_runner ? 1 : 0
  project = local.p.project_id
  name    = local.warm_topic
  labels  = merge(local.p.labels, { workspace = local.ws })
}

# Ack deadline 60 s; an unacknowledged offer is kept 10 minutes, long enough
# for a replacement instance to start, and then dropped (the job has the run
# anyway). No dead-letter topic: an offer is either taken or expires.
resource "google_pubsub_subscription" "warm" {
  count                      = var.warm_runner ? 1 : 0
  project                    = local.p.project_id
  name                       = local.warm_topic
  topic                      = google_pubsub_topic.warm[0].id
  ack_deadline_seconds       = 60
  message_retention_duration = "600s"
  labels                     = merge(local.p.labels, { workspace = local.ws })
  expiration_policy {
    ttl = ""
  }
}

resource "google_pubsub_topic_iam_member" "api_publishes" {
  count   = var.warm_runner ? 1 : 0
  project = local.p.project_id
  topic   = google_pubsub_topic.warm[0].name
  role    = "roles/pubsub.publisher"
  member  = local.p.api_member
}

resource "google_pubsub_subscription_iam_member" "runner_subscribes" {
  count        = var.warm_runner ? 1 : 0
  project      = local.p.project_id
  subscription = google_pubsub_subscription.warm[0].name
  role         = "roles/pubsub.subscriber"
  member       = google_service_account.runner.member
}

resource "google_cloud_run_v2_worker_pool" "warm" {
  count               = var.warm_runner ? 1 : 0
  project             = local.p.project_id
  name                = local.warm_pool_name
  location            = local.p.region
  deletion_protection = false
  labels              = merge(local.p.labels, { workspace = local.ws })

  scaling {
    scaling_mode          = "MANUAL"
    manual_instance_count = 1
  }

  template {
    labels          = merge(local.p.labels, { workspace = local.ws })
    service_account = google_service_account.runner.email

    # The job's network path, exactly (the conformance suite compares them).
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
        limits = local.warm_limits
      }
      # The job's environment (with SPECPLAN_RUN_CLAIM), plus warm mode and
      # the subscription it pulls from.
      dynamic "env" {
        for_each = concat(local.runner_env, [
          { name = "SPECPLAN_RUNNER_MODE", value = "warm" },
          { name = "SPECPLAN_WARM_SUBSCRIPTION", value = google_pubsub_subscription.warm[0].id },
        ])
        content {
          name  = env.value.name
          value = env.value.value
        }
      }
    }
  }

  lifecycle {
    precondition {
      condition     = can(regex("^[a-z]([a-z0-9-]{0,47}[a-z0-9])?$", local.warm_pool_name))
      error_message = "Workspace ${local.ws}: the warm runner's worker pool name ${local.warm_pool_name} is not a valid Cloud Run name (1-49 characters)."
    }
  }

  # The instance reads run inputs and pulls offers as soon as it starts.
  depends_on = [
    google_storage_managed_folder_iam_member.runner_read,
    google_storage_bucket_iam_member.runner_create_output,
    google_storage_bucket_iam_member.runner_policy_archive,
    google_pubsub_subscription_iam_member.runner_subscribes,
  ]
}

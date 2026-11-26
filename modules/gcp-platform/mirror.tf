# Image mirror (T117, FR-054): with image_mirror on, Cloud Run pulls both images
# through Artifact Registry remote repositories in this project instead of from
# the public registry. A remote repository fetches an image from upstream on
# first pull and keeps it, so a deleted or unreachable upstream image keeps
# working once cached. One repository per upstream registry; nothing is pushed
# and no upstream credentials are stored. The images keep their digests.
#
# Cloud Run's service agent reads Artifact Registry in its own project without a
# grant, so no IAM binding is added. Fixed cost: none. Storage is 0.10 USD per GB
# a month above the 0.5 GB a month each billing account gets free; pulls by Cloud
# Run in the same region transfer nothing billable (Artifact Registry pricing,
# November 2026).

locals {
  mirror_sources = {
    for k, i in var.images : k => try(
      regex("^(?P<host>[^/]+)/(?P<path>[a-z0-9._/-]+)@(?P<digest>sha256:[0-9a-f]{64})$", i),
      { host = "", path = "", digest = "" },
    )
  }
  mirror_hosts = toset([for s in values(local.mirror_sources) : s.host])
  # Repository IDs: lowercase letters, digits, and hyphens, at most 63.
  mirror_repository_ids = { for h in local.mirror_hosts : h => trimsuffix(substr("${var.name}-mirror-${replace(lower(h), "/[^a-z0-9]+/", "-")}", 0, 63), "-") }

  # <region>-docker.pkg.dev/<project>/<repository>/<upstream path>@<digest>. The
  # reference is built from the repository's own registry_uri, so the API
  # service and the jobs are created only after the repository exists.
  images = var.image_mirror ? {
    for k, s in local.mirror_sources : k => "${google_artifact_registry_repository.mirror[s.host].registry_uri}/${s.path}@${s.digest}"
  } : var.images
}

resource "google_project_service" "artifactregistry" {
  count              = var.image_mirror ? 1 : 0
  project            = var.project_id
  service            = "artifactregistry.googleapis.com"
  disable_on_destroy = false
}

resource "google_artifact_registry_repository" "mirror" {
  for_each      = var.image_mirror ? local.mirror_hosts : toset([])
  project       = var.project_id
  location      = var.region
  repository_id = local.mirror_repository_ids[each.key]
  description   = "${var.name}: pull-through cache of ${each.key} for the platform's images."
  format        = "DOCKER"
  mode          = "REMOTE_REPOSITORY"
  labels        = var.labels

  remote_repository_config {
    description = "${each.key}, anonymous"
    docker_repository {
      public_repository = each.key == "docker.io" ? "DOCKER_HUB" : null
      dynamic "custom_repository" {
        for_each = each.key == "docker.io" ? [] : [each.key]
        content {
          uri = "https://${custom_repository.value}"
        }
      }
    }
  }

  lifecycle {
    precondition {
      condition     = each.key != "" && !can(regex("(^|\\.)(pkg\\.dev|gcr\\.io)$", each.key))
      error_message = "image_mirror: ${each.key == "" ? "an image is not <registry>/<path>@sha256:<digest>" : "${each.key} is already Google's registry; Cloud Run pulls from it directly. Mirror images from an external registry (ghcr.io, docker.io, quay.io, ...)"}."
    }
  }

  depends_on = [google_project_service.artifactregistry]
}

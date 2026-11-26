variable "crosscloud_inputs" {
  description = "The crosscloud_inputs output of deploy/azure, unchanged: names the Azure host's runners already use (the audience, the pool and provider IDs, each workspace's service account ID), its tenant, the GCP project, and each workspace with gcs state (its managed identity and gcs state locations)."
  type = object({
    name           = string
    tenant_id      = string
    project_id     = string
    project_number = string
    audience       = string
    pool_id        = string
    provider_id    = string
    workspaces = map(object({
      principal_id       = string
      service_account_id = string
      state_locations = list(object({
        bucket = string
        prefix = string
      }))
    }))
  })

  validation {
    condition = (
      can(regex("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$", var.crosscloud_inputs.tenant_id)) &&
      can(regex("^[a-z][a-z0-9-]{4,28}[a-z0-9]$", var.crosscloud_inputs.project_id)) &&
      can(regex("^[1-9][0-9]{0,19}$", var.crosscloud_inputs.project_number))
    )
    error_message = "crosscloud_inputs: tenant_id is a lowercase GUID, project_id a GCP project ID, project_number its number. Set gcp_state in deploy/azure first."
  }
  validation {
    # The audience application's ID URI, in a form Entra accepts for a
    # single-tenant application without a verified domain: api://<tenant>/<name>.
    condition     = can(regex("^api://${var.crosscloud_inputs.tenant_id}/[a-z][a-z0-9-]{2,40}$", var.crosscloud_inputs.audience))
    error_message = "crosscloud_inputs.audience must be api://<tenant id>/<name>, as deploy/azure derives it."
  }
  validation {
    condition = (
      can(regex("^[a-z0-9][a-z0-9-]{2,30}[a-z0-9]$", var.crosscloud_inputs.pool_id)) && !startswith(var.crosscloud_inputs.pool_id, "gcp-") &&
      can(regex("^[a-z0-9][a-z0-9-]{2,30}[a-z0-9]$", var.crosscloud_inputs.provider_id)) && !startswith(var.crosscloud_inputs.provider_id, "gcp-")
    )
    error_message = "crosscloud_inputs: pool_id and provider_id are 4-32 lowercase letters, digits, and hyphens, not starting with gcp-."
  }
  validation {
    condition     = alltrue([for ws, w in var.crosscloud_inputs.workspaces : can(regex("^[a-z0-9][a-z0-9-]{1,38}[a-z0-9]$", ws))])
    error_message = "crosscloud_inputs.workspaces: workspace names use lowercase letters, digits, and hyphens, 3-40 characters."
  }
  validation {
    condition = alltrue([for w in values(var.crosscloud_inputs.workspaces) :
      can(regex("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$", w.principal_id)) &&
      can(regex("^[a-z][a-z0-9-]{4,28}[a-z0-9]$", w.service_account_id))
    ])
    error_message = "crosscloud_inputs.workspaces: principal_id is the managed identity's object (principal) ID, a lowercase GUID; service_account_id a service account ID."
  }
  validation {
    condition     = length(distinct([for w in values(var.crosscloud_inputs.workspaces) : w.principal_id])) == length(var.crosscloud_inputs.workspaces)
    error_message = "crosscloud_inputs.workspaces: each workspace has its own managed identity (Principle IV)."
  }
  validation {
    condition = alltrue(flatten([for w in values(var.crosscloud_inputs.workspaces) : [for l in w.state_locations :
      can(regex("^[a-z0-9][a-z0-9_.-]{1,220}[a-z0-9]$", l.bucket)) &&
      (l.prefix == "" || (endswith(l.prefix, "/") && !startswith(l.prefix, "/") && !strcontains(l.prefix, "..")))
    ]]))
    error_message = "crosscloud_inputs.workspaces: each gcs location needs a bucket, and a prefix that is empty (the whole bucket) or ends in \"/\" (a managed folder)."
  }
  validation {
    # No two workspaces' locations overlap.
    condition = alltrue(flatten([
      for i, a in flatten([for ws, w in var.crosscloud_inputs.workspaces : [for l in w.state_locations : merge(l, { ws = ws })]]) : [
        for j, b in flatten([for ws, w in var.crosscloud_inputs.workspaces : [for l in w.state_locations : merge(l, { ws = ws })]]) :
        i >= j || a.bucket != b.bucket || !(startswith(a.prefix, b.prefix) || startswith(b.prefix, a.prefix))
      ]
    ]))
    error_message = "crosscloud_inputs.workspaces: two gcs state locations overlap (same bucket, and one prefix starts with the other)."
  }
}

variable "read_scopes" {
  description = "Per workspace: GCP projects its plan identity may read for refresh. Each gets a custom plan-reader role with base_read_permissions and the workspace's extra_read_actions. Default none."
  type        = map(list(string))
  default     = {}
  validation {
    condition     = alltrue(flatten([for s in values(var.read_scopes) : [for p in s : can(regex("^[a-z][a-z0-9-]{4,28}[a-z0-9]$", p))]]))
    error_message = "read_scopes: GCP project IDs."
  }
}

variable "base_read_permissions" {
  description = "Control-plane read permissions in every plan-reader role. The default is deploy/gcp's list (a test keeps them equal); every entry must pass the shared allowlist (modules/read-actions)."
  type        = list(string)
  default = [
    "resourcemanager.projects.get",
    "resourcemanager.projects.getIamPolicy",
    "serviceusage.services.get",
    "serviceusage.services.list",
    "iam.roles.get",
    "iam.roles.list",
    "iam.serviceAccounts.get",
    "iam.serviceAccounts.getIamPolicy",
    "iam.serviceAccounts.list",
    "storage.buckets.get",
    "storage.buckets.getIamPolicy",
    "storage.buckets.list",
    "storage.managedFolders.get",
    "storage.managedFolders.getIamPolicy",
    "secretmanager.secrets.get",
    "secretmanager.secrets.getIamPolicy",
    "secretmanager.secrets.list",
    "secretmanager.versions.get",
    "secretmanager.versions.list",
    "compute.addresses.get",
    "compute.disks.get",
    "compute.firewalls.get",
    "compute.globalAddresses.get",
    "compute.instances.get",
    "compute.networks.get",
    "compute.projects.get",
    "compute.regions.get",
    "compute.routers.get",
    "compute.routes.get",
    "compute.subnetworks.get",
    "compute.zones.get",
    "dns.changes.get",
    "dns.managedZones.get",
    "dns.resourceRecordSets.get",
    "dns.resourceRecordSets.list",
    "run.jobs.get",
    "run.jobs.getIamPolicy",
    "run.services.get",
    "run.services.getIamPolicy",
    "pubsub.subscriptions.get",
    "pubsub.subscriptions.getIamPolicy",
    "pubsub.topics.get",
    "pubsub.topics.getIamPolicy",
    "cloudkms.cryptoKeys.get",
    "cloudkms.cryptoKeys.getIamPolicy",
    "cloudkms.keyRings.get",
    "artifactregistry.repositories.get",
    "artifactregistry.repositories.getIamPolicy",
    "logging.sinks.get",
    "logging.buckets.get",
    "monitoring.alertPolicies.get",
    "iam.workloadIdentityPools.get",
    "iam.workloadIdentityPoolProviders.get",
  ]
}

variable "extra_read_actions" {
  description = "Per workspace: extra permissions for its plan-reader role, from the shared allowlist (modules/read-actions): verbs get, list, getIamPolicy outside refused prefixes. Default none."
  type        = map(list(string))
  default     = {}
}

variable "labels" {
  description = "Added to every resource that takes labels, with app and managed-by set by the root."
  type        = map(string)
  default     = {}
}

variable "iam_propagation_seconds" {
  description = "How long the apply waits after the grants, so a plan started right after it finds them in effect."
  type        = number
  default     = 120
}

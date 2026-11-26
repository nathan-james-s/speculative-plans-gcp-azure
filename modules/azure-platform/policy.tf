# The adopter's plan policy archive (plan_policy_bundle.source = "archive"):
# a gzip-compressed tar of Rego files, uploaded to the platform container
# under one fixed key outside ws/ and content/, so no workspace's run-data
# grant and no retention rule reaches it. Each workspace's runner may read
# that one blob (modules/azure-workspace, policy_archive); the runner checks
# its SHA-256 before unpacking it (internal/runner/policyarchive.go).
#
# Platform storage takes identity-based access only, and Owner holds no data
# action, so the deployer gets a role of its own to upload the archive: blob
# read, write, and delete, with a condition that allows them on the archive's
# path only. Nothing is created without an archive.

locals {
  plan_policy_key = "policy/plan-policy.tar.gz"
  blob_c          = "Microsoft.Storage/storageAccounts/blobServices/containers"
}

resource "azurerm_role_definition" "policy_writer" {
  count       = var.plan_policy_archive == null ? 0 : 1
  name        = "${var.name}-policy-writer-${local.suffix}"
  scope       = azurerm_storage_account.platform.id
  description = "Speculative plan deployer: upload, replace, and delete the plan policy archive in platform storage. Assigned only with a condition naming that one blob."

  permissions {
    data_actions = [
      "${local.blob_c}/blobs/read",
      "${local.blob_c}/blobs/write",
      "${local.blob_c}/blobs/delete",
    ]
  }

  assignable_scopes = [azurerm_storage_account.platform.id]
}

resource "azurerm_role_assignment" "deployer_policy" {
  count              = var.plan_policy_archive == null ? 0 : 1
  scope              = azurerm_storage_container.platform.id
  role_definition_id = azurerm_role_definition.policy_writer[0].role_definition_resource_id
  principal_id       = local.deployer_object_id
  description        = "Terraform uploads the plan policy archive, and nothing else"
  condition_version  = "2.0"
  condition          = <<-EOT
    (
     (
      !(ActionMatches{'${local.blob_c}/blobs/read'})
      AND
      !(ActionMatches{'${local.blob_c}/blobs/write'})
      AND
      !(ActionMatches{'${local.blob_c}/blobs/delete'})
     )
     OR
     (
      @Resource[${local.blob_c}:name] StringEquals '${azurerm_storage_container.platform.name}'
      AND
      @Resource[${local.blob_c}/blobs:path] StringEquals '${local.plan_policy_key}'
     )
    )
  EOT
}

# The runners' read of the archive: blob read only (no list, which the
# condition refuses because a list request names no blob; no write, no add,
# no delete), assigned per workspace with a condition naming the archive.
resource "azurerm_role_definition" "policy_reader" {
  count       = var.plan_policy_archive == null ? 0 : 1
  name        = "${var.name}-policy-reader-${local.suffix}"
  scope       = azurerm_storage_account.platform.id
  description = "Speculative plan runner: read the plan policy archive. Assigned only with a condition naming that one blob."

  permissions {
    data_actions = ["${local.blob_c}/blobs/read"]
  }

  assignable_scopes = [azurerm_storage_account.platform.id]
}

# Role assignments take a while to apply to the data plane.
resource "time_sleep" "deployer_policy" {
  count           = var.plan_policy_archive == null ? 0 : 1
  create_duration = "90s"
  triggers = {
    assignment = azurerm_role_assignment.deployer_policy[0].id
  }
}

# Replaced whenever the archive's bytes change (content_md5 forces a new
# blob); the SHA-256 the runners check travels in their environment.
resource "azurerm_storage_blob" "plan_policy" {
  count                = var.plan_policy_archive == null ? 0 : 1
  name                 = local.plan_policy_key
  storage_container_id = azurerm_storage_container.platform.id
  type                 = "Block"
  source               = var.plan_policy_archive.path
  content_type         = "application/gzip"
  content_md5          = filemd5(var.plan_policy_archive.path)
  metadata             = { sha256 = var.plan_policy_archive.sha256 }

  depends_on = [time_sleep.deployer_policy]
}

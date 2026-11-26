# Platform storage: bundles and run output (blobs), registry and runs (table),
# and per-workspace dispatch queues (created by modules/azure-workspace).
# Identity-only access: no account keys, no shared access signatures, no public
# blobs, TLS 1.2 or later (FR-052).
resource "azurerm_storage_account" "platform" {
  name                              = "${local.compact}${local.suffix}"
  resource_group_name               = azurerm_resource_group.platform.name
  location                          = azurerm_resource_group.platform.location
  account_tier                      = "Standard"
  account_replication_type          = "LRS"
  account_kind                      = "StorageV2"
  shared_access_key_enabled         = false
  default_to_oauth_authentication   = true
  allow_nested_items_to_be_public   = false
  cross_tenant_replication_enabled  = false
  https_traffic_only_enabled        = true
  min_tls_version                   = "TLS1_2"
  infrastructure_encryption_enabled = true
  local_user_enabled                = false
  sftp_enabled                      = false
  # Minimal profile: reachable over the internet, identity required. The
  # hardened profile adds a firewall: only the environment's subnet (through its
  # service endpoint) and the operators' ranges get through; then the identity
  # is still required.
  public_network_access = "Enabled"
  tags                  = var.tags

  dynamic "network_rules" {
    for_each = var.network == null ? [] : [var.network]
    content {
      default_action             = "Deny"
      bypass                     = ["None"]
      virtual_network_subnet_ids = [network_rules.value.subnet_id]
      # The storage firewall takes a single address without /32.
      ip_rules = [for c in network_rules.value.operator_cidrs : trimsuffix(c, "/32")]
    }
  }

  blob_properties {
    delete_retention_policy {
      days = 7
    }
    container_delete_retention_policy {
      days = 7
    }
  }
}

resource "azurerm_storage_container" "platform" {
  name                  = "platform"
  storage_account_id    = azurerm_storage_account.platform.id
  container_access_type = "private"
}

resource "azurerm_storage_table" "records" {
  name               = "records"
  storage_account_id = azurerm_storage_account.platform.id
}

# Retention (FR-052): run requests, bundles, and output under ws/, and
# deduplicated uploads under content/, are deleted retention.output_days after
# they were written. Every object the platform stores is under one of the two
# prefixes (internal/model/run.go).
#
# Run and audit records are in Table Storage, which has no lifecycle rules.
# Removing old ones is the Plan API's job: it gets both periods as
# SPECPLAN_RETENTION_OUTPUT_DAYS and SPECPLAN_RETENTION_AUDIT_DAYS (api.tf).
# Nothing here deletes them. The audit copy in Log Analytics is kept
# retention.audit_days by the audit workspace (monitoring.tf).
resource "azurerm_storage_management_policy" "retention" {
  storage_account_id = azurerm_storage_account.platform.id

  rule {
    name    = "run-output"
    enabled = true
    filters {
      blob_types   = ["blockBlob"]
      prefix_match = ["platform/ws/", "platform/content/"]
    }
    actions {
      base_blob {
        delete_after_days_since_modification_greater_than = var.retention.output_days
      }
      snapshot {
        delete_after_days_since_creation_greater_than = var.retention.output_days
      }
    }
  }
}

# The deployer writes workspace and assignment records at apply.
resource "azurerm_role_assignment" "deployer_records" {
  scope                = azurerm_storage_table.records.id
  role_definition_name = "Storage Table Data Contributor"
  principal_id         = local.deployer_object_id
  description          = "Terraform writes the workspace registry and assignments"
}

# Role assignments take a while to apply to the data plane.
resource "time_sleep" "deployer_roles" {
  create_duration = "90s"
  triggers = {
    records = azurerm_role_assignment.deployer_records.id
  }
}

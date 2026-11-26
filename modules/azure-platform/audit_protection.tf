# Audit data on the hardened profile: kept from deletion, by Azure and by
# Terraform. On minimal, destroy removes it with everything else.
#
# Audit data is in two places: audit records in the records table (Table
# Storage, which has no soft delete) and the audit copy in the audit Log
# Analytics workspace. On the hardened profile each gets a CanNotDelete
# management lock:
#
# - Azure refuses to delete the locked table or workspace, and the platform's
#   resource group with them, for anyone, until someone who may delete locks
#   (Owner or User Access Administrator) removes the lock. Reading, writing
#   entities, and changing settings still work; a lock covers the control
#   plane only.
# - prevent_destroy makes Terraform refuse, at plan time, any plan that would
#   delete a lock: `destroy`, switching to minimal, and a change that would
#   replace the audit workspace or the table. Nothing is deleted before the
#   refusal. docs/deploy-azure.md ("Destroy") gives the deliberate steps.
#
# Not locked: the storage account itself. A lock is inherited by child
# resources, and the account's queues are deleted through Azure Resource
# Manager when a workspace is removed, so a lock on the account would break
# offboarding. The lock on the table already keeps the resource group from
# being deleted; deleting the account directly stays possible for an Owner, and
# Azure can recover a deleted storage account for 14 days.
#
# The deploy root also keeps a destroyed Log Analytics workspace soft-deleted
# for 14 days on hardened (permanently_delete_on_destroy is off there), so a
# workspace deleted after its lock was removed can still be recovered.
locals {
  protect_audit = var.profile == "hardened"

  # What each lock keeps: its scope, and that resource's name for reviewers
  # and tests (a plan doesn't always know an ID).
  audit_locks = {
    audit-logs    = { scope = azurerm_log_analytics_workspace.audit.id, target = azurerm_log_analytics_workspace.audit.name }
    audit-records = { scope = azurerm_storage_table.records.id, target = azurerm_storage_table.records.name }
  }
  audit_lock_targets = { for k, l in local.audit_locks : k => l.target if local.protect_audit }
}

resource "azurerm_management_lock" "audit" {
  for_each   = local.protect_audit ? local.audit_locks : {}
  name       = "${var.name}-keep-${each.key}"
  scope      = each.value.scope
  lock_level = "CanNotDelete"
  notes      = "Speculative plan platform, hardened profile: audit data. Remove this lock deliberately before destroying the platform (docs/deploy-azure.md, Destroy)."

  lifecycle {
    prevent_destroy = true
  }
}

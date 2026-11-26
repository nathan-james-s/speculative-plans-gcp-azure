# Registry records (data-model.md: declared in Terraform, written at apply).
# Layout matches internal/cloud/azure.RecordStore: partition key = kind; row
# key = the record key with ! % / \ # ? ' + written as !XX; data = base64 of
# the JSON split into 32768-character properties D0..Dn. Keys follow the Plan API's
# conventions: workspaces/<name> and assignments/<PrincipalKey>~<workspace>.

locals {
  workspace_record = {
    name                    = var.workspace
    state_locations         = local.state_locations
    runner_ref              = local.job_name
    identity_ref            = azurerm_user_assigned_identity.runner.principal_id
    third_party_credentials = var.config.third_party_credentials
    extra_read_actions      = var.config.extra_read_actions
    run_timeout             = var.config.run_timeout_minutes * 60 * 1000000000 # time.Duration, nanoseconds
  }

  records = merge(
    { "workspaces|${var.workspace}" = local.workspace_record },
    { for a in var.assignments :
      # PrincipalKey escapes ':' and '/' as %3A and %2F; the store then writes
      # '%' as !25. Principals are validated to contain no other special
      # characters.
      "assignments|${replace(replace(replace(a.principal, "%", "%25"), ":", "%3A"), "/", "%2F")}~${var.workspace}" => {
        principal   = a.principal
        caller_type = a.caller_type
        workspace   = var.workspace
        operations  = a.operations
        quota       = a.quota
      }
    },
  )
}

resource "azurerm_storage_table_entity" "record" {
  for_each         = local.records
  storage_table_id = var.platform.records_table_id
  partition_key    = split("|", each.key)[0]
  row_key          = replace(split("|", each.key)[1], "%", "!25")
  entity = {
    for i in range(ceil(length(base64encode(jsonencode(each.value))) / 32768)) :
    "D${i}" => substr(base64encode(jsonencode(each.value)), i * 32768, 32768)
  }

  # Wait until the deployer's data role on the table has taken effect.
  depends_on = [terraform_data.records_ready]
}

resource "terraform_data" "records_ready" {
  input = var.platform.records_ready
}

output "state" {
  description = "Where the units keep state: one container, with a path prefix per workspace."
  value = {
    resource_group = azurerm_resource_group.estate.name
    account        = azurerm_storage_account.state.name
    account_id     = azurerm_storage_account.state.id
    container      = azurerm_storage_container.state.name
    prefixes       = local.prefixes
  }
}

output "workload_resource_group" {
  description = "The resource group the units manage."
  value = {
    name = azurerm_resource_group.workload.name
    id   = azurerm_resource_group.workload.id
  }
}

output "apply_identity" {
  description = "The stand-in apply identity (the adopter's CI/CD)."
  value = {
    client_id    = azurerm_user_assigned_identity.apply.client_id
    principal_id = azurerm_user_assigned_identity.apply.principal_id
    id           = azurerm_user_assigned_identity.apply.id
  }
}

output "planted_secret" {
  description = "The secret the units' state holds. Set it as the value of the Key Vault secret named in planted_secret_name after the platform is deployed. Null with generate_planted_secret = false: then you pick the value."
  value       = one(random_password.planted[*].result)
  sensitive   = true
}

output "planted_secret_name" {
  description = "The third-party credential (Key Vault secret) name the primary workspace maps to TF_VAR_DB_PASSWORD."
  value       = "payments-db-password"
}

output "access_logs" {
  description = "The Log Analytics workspace that receives the state account's access logs."
  value = {
    id           = azurerm_log_analytics_workspace.estate.id
    workspace_id = azurerm_log_analytics_workspace.estate.workspace_id
  }
}

output "workspaces" {
  description = "The estate's workspaces in the shape of deploy/azure's workspaces variable: the primary and the other one, and with conformance on the reader (conformance.tf)."
  value = merge({
    (var.workspaces.primary) = {
      state_locations = [{
        backend   = "azurerm"
        account   = azurerm_storage_account.state.name
        container = azurerm_storage_container.state.name
        prefix    = local.prefixes.primary
      }]
      read_scopes = [local.workload_id]
      developers = concat(var.developers, [
        for k in ["caller", "other_caller"] : "entra:${azurerm_user_assigned_identity.test[k].principal_id}" if var.conformance
      ])
      third_party_credentials = { TF_VAR_DB_PASSWORD = "payments-db-password" }
      extra_read_actions      = []
      run_timeout_minutes     = 30
      warm_runner             = var.warm_runner
    }
    (var.workspaces.other) = {
      state_locations = [{
        backend   = "azurerm"
        account   = azurerm_storage_account.state.name
        container = azurerm_storage_container.state.name
        prefix    = local.prefixes.other
      }]
      read_scopes = []
      # The conformance suite plans in both workspaces at once (SC-005) as the
      # second caller; the first caller stays unassigned here, so its claim on
      # this workspace is a forged one.
      developers = concat(var.other_developers, [
        for k in ["other_caller"] : "entra:${azurerm_user_assigned_identity.test[k].principal_id}" if var.conformance
      ])
      third_party_credentials = {}
      extra_read_actions      = []
      run_timeout_minutes     = 30
      warm_runner             = false
    }
  }, local.reader_workspace)
}

output "substitutions" {
  description = "Text to replace in a copy of examples/sample-estate/azure/live, and its value for this estate: the state account placeholder, and the workload resource group, which the units name for name = \"specplan\"."
  value = {
    REPLACE_WITH_STATE_ACCOUNT    = azurerm_storage_account.state.name
    "rg-specplan-estate-workload" = azurerm_resource_group.workload.name
  }
}

output "conformance" {
  description = "Test issuer and identities for the conformance suite; null unless conformance is on."
  value = var.conformance ? {
    issuer           = local.issuer_url
    issuer_account   = azurerm_storage_account.issuer[0].name
    issuer_container = azurerm_storage_container.issuer[0].name
    identities = merge(
      { for k, v in azurerm_user_assigned_identity.test : k => {
        client_id    = v.client_id
        principal_id = v.principal_id
        id           = v.id
        subject      = azurerm_federated_identity_credential.test[k].subject
      } },
      { apply = {
        client_id    = azurerm_user_assigned_identity.apply.client_id
        principal_id = azurerm_user_assigned_identity.apply.principal_id
        id           = azurerm_user_assigned_identity.apply.id
        subject      = azurerm_federated_identity_credential.apply[0].subject
      } },
    )
  } : null
}

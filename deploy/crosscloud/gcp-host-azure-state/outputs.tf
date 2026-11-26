output "azure_state" {
  description = "Set this as azure_state in deploy/gcp and apply it again: the runners then get their workspace's client ID (a name, not a secret)."
  value = {
    tenant_id       = var.crosscloud_inputs.azure_state.tenant_id
    subscription_id = var.crosscloud_inputs.azure_state.subscription_id
    client_ids      = { for ws, i in azurerm_user_assigned_identity.plan : ws => i.client_id }
  }
  depends_on = [time_sleep.rbac]
}

output "identities" {
  description = "Per workspace: the Azure plan identity, the Google identity it trusts, and every role it holds, for review."
  value = { for ws, i in azurerm_user_assigned_identity.plan : ws => {
    client_id    = i.client_id
    principal_id = i.principal_id
    trusts = {
      issuer   = azurerm_federated_identity_credential.google[ws].issuer
      subject  = azurerm_federated_identity_credential.google[ws].subject
      audience = azurerm_federated_identity_credential.google[ws].audience
    }
    state_access = [for k, a in azurerm_role_assignment.state : {
      scope     = a.scope
      role      = a.role_definition_name
      condition = a.condition
    } if local.locations[k].ws == ws]
    read_scopes        = local.read_scopes[ws]
    extra_read_actions = lookup(local.extra_actions, ws, [])
  } }
}

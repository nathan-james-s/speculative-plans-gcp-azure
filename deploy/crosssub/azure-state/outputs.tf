output "state_access" {
  description = "Per workspace: every state role its plan identity holds in this subscription (scope, role, ABAC condition; null for a whole container), for review. Compare with deploy/azure's workspace_identities.<workspace>.external_state."
  value = { for ws in keys(var.state_locations) : ws => [for k, a in azurerm_role_assignment.state : {
    scope     = a.scope
    role      = a.role_definition_name
    condition = a.condition
  } if local.locations[k].ws == ws] }
  depends_on = [time_sleep.rbac]
}

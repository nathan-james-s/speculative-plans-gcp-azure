output "identities" {
  description = "Per workspace: the agent identity (object ID, client ID, the principal the Plan API sees in its tokens, sponsor) and its blueprint (object ID, for Graph updates such as adding the runtime's federated credential; client ID, which the runtime authenticates as; principal object ID)."
  value = { for ws in var.workspaces : ws => {
    object_id = msgraph_resource.agent[ws].id
    client_id = lower(msgraph_resource.agent[ws].output.client_id)
    principal = local.assignments[ws].principal
    sponsor   = var.sponsors[ws]
    blueprint = {
      object_id           = msgraph_resource.blueprint[ws].id
      client_id           = msgraph_resource.blueprint[ws].output.client_id
      principal_object_id = msgraph_resource.blueprint_principal[ws].id
    }
  } }
}

output "assignments" {
  description = "The assignment written for each agent identity (model.Assignment), keyed by workspace."
  value       = local.assignments
}

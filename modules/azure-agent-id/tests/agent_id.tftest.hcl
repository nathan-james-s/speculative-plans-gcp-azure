# modules/azure-agent-id offline, with mocked providers: `tofu test` or
# `terraform test` in modules/azure-agent-id. These prove what the module asks
# Microsoft Graph and the record store for. That Graph creates agent identities
# from these requests, and that their tokens reach the Plan API, is proven only
# against a real tenant (docs/spikes/agent-id.md).

mock_provider "azurerm" {}

# The module makes no directory lookup: the Plan API's service principal and its
# caller role are inputs (a lookup straight after the principal's creation found
# nothing on a real tenant).
mock_provider "azuread" {}

# Graph returns upper-case GUIDs here, to prove the principal is lower-cased.
mock_provider "msgraph" {
  mock_resource "msgraph_resource" {
    defaults = {
      id     = "00000000-0000-0000-0000-0000000000b1"
      output = { client_id = "00000000-0000-0000-0000-0000000000BC" }
    }
  }
}

variables {
  name       = "specplan"
  workspaces = ["team-a", "team-b"]
  sponsors = {
    team-a = "entra:00000000-0000-0000-0000-000000000011"
    team-b = "entra:00000000-0000-0000-0000-000000000012"
  }
  api = {
    object_id      = "00000000-0000-0000-0000-0000000000a1"
    caller_role_id = "00000000-0000-0000-0000-0000000000e1"
  }
  records = {
    table_id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.Storage/storageAccounts/plat/tableServices/default/tables/records"
    ready    = "ready"
  }
  tags = { app = "specplan", managed-by = "terraform" }
}

run "one_identity_per_workspace_each_with_its_sponsor" {
  command = apply

  override_resource {
    target = msgraph_resource.blueprint["team-b"]
    values = { output = { client_id = "00000000-0000-0000-0000-0000000000BD" } }
  }

  assert {
    condition     = toset(keys(msgraph_resource.agent)) == toset(["team-a", "team-b"])
    error_message = "one agent identity per workspace: ${jsonencode(keys(msgraph_resource.agent))}"
  }
  assert {
    condition     = msgraph_resource.agent["team-a"].body["sponsors@odata.bind"] == ["https://graph.microsoft.com/v1.0/directoryObjects/00000000-0000-0000-0000-000000000011"]
    error_message = "team-a's identity must have exactly team-a's sponsor: ${jsonencode(msgraph_resource.agent["team-a"].body)}"
  }
  assert {
    condition     = msgraph_resource.agent["team-b"].body["sponsors@odata.bind"] == ["https://graph.microsoft.com/v1.0/directoryObjects/00000000-0000-0000-0000-000000000012"]
    error_message = "team-b's identity must have exactly team-b's sponsor"
  }
  # Each workspace has its own blueprint, sponsored by its own sponsor only, and
  # its agent identity is created from that blueprint.
  assert {
    condition = alltrue([for ws, a in msgraph_resource.agent :
      a.url == "servicePrincipals/microsoft.graph.agentIdentity" &&
      a.body.displayName == "specplan-${ws}" &&
      a.body.agentIdentityBlueprintId == msgraph_resource.blueprint[ws].output.client_id
    ]) && msgraph_resource.agent["team-b"].body.agentIdentityBlueprintId == "00000000-0000-0000-0000-0000000000BD"
    error_message = "agent identities are created from their own workspace's blueprint at the agentIdentity URL"
  }
  assert {
    condition = alltrue([for ws, b in msgraph_resource.blueprint :
      b.url == "applications/microsoft.graph.agentIdentityBlueprint" &&
      b.body.displayName == "specplan-${ws}-blueprint" &&
      jsonencode(b.body["sponsors@odata.bind"]) == jsonencode(msgraph_resource.agent[ws].body["sponsors@odata.bind"]) &&
      msgraph_resource.blueprint_principal[ws].url == "servicePrincipals/microsoft.graph.agentIdentityBlueprintPrincipal" &&
      msgraph_resource.blueprint_principal[ws].body.appId == b.output.client_id
    ]) && length(msgraph_resource.blueprint) == 2 && length(msgraph_resource.blueprint_principal) == 2
    error_message = "one blueprint and principal per workspace, sponsored by the workspace's sponsor"
  }
  assert {
    condition = alltrue([for t in [
      msgraph_resource.blueprint["team-a"].body.tags,
      msgraph_resource.blueprint_principal["team-a"].body.tags,
      msgraph_resource.agent["team-a"].body.tags,
    ] : jsonencode(t) == jsonencode(["app=specplan", "managed-by=terraform"])])
    error_message = "tags: ${jsonencode(msgraph_resource.blueprint["team-a"].body.tags)}"
  }
}

# Principle IV: no platform identity has a key or client secret, and the
# deployment's state holds no secret. The module sends no credential.
run "no_credential_is_created" {
  command = plan

  assert {
    condition = alltrue([for b in concat([for x in values(msgraph_resource.blueprint) : x.body], [for a in values(msgraph_resource.agent) : a.body]) :
      length(setintersection(keys(b), ["passwordCredentials", "keyCredentials", "federatedIdentityCredentials"])) == 0
    ])
    error_message = "the module must not create credentials"
  }
}

# The principal the Plan API gives an agent identity's token
# (internal/auth/entra.go: entra:agent:<azp>), as a cloud agent in its own
# workspace only, with plan and drift, and the API's caller role.
run "each_identity_is_a_cloud_agent_of_its_workspace" {
  command = apply

  assert {
    condition = jsonencode(output.assignments["team-a"]) == jsonencode({
      caller_type = "cloud_agent"
      operations  = ["plan", "drift"]
      principal   = "entra:agent:00000000-0000-0000-0000-0000000000bc"
      quota       = null
      workspace   = "team-a"
    })
    error_message = "assignment: ${jsonencode(output.assignments["team-a"])}"
  }
  # The record the Plan API reads (modules/azure-workspace/records.tf layout).
  assert {
    condition = (
      azurerm_storage_table_entity.assignment["team-a"].partition_key == "assignments" &&
      azurerm_storage_table_entity.assignment["team-a"].row_key == "entra!253Aagent!253A00000000-0000-0000-0000-0000000000bc~team-a" &&
      jsondecode(base64decode(azurerm_storage_table_entity.assignment["team-a"].entity.D0)) == output.assignments["team-a"]
    )
    error_message = "record: ${azurerm_storage_table_entity.assignment["team-a"].row_key}"
  }
  assert {
    condition     = output.assignments["team-b"].workspace == "team-b" && azurerm_storage_table_entity.assignment["team-b"].row_key == "entra!253Aagent!253A00000000-0000-0000-0000-0000000000bc~team-b"
    error_message = "each identity is assigned only to its own workspace"
  }
  assert {
    condition = alltrue([for ws, r in azuread_app_role_assignment.caller :
      r.app_role_id == "00000000-0000-0000-0000-0000000000e1" &&
      r.resource_object_id == "00000000-0000-0000-0000-0000000000a1" &&
      r.principal_object_id == msgraph_resource.agent[ws].id
    ]) && length(azuread_app_role_assignment.caller) == 2
    error_message = "each agent identity gets the API's caller role"
  }
  assert {
    condition     = output.identities["team-a"].principal == "entra:agent:00000000-0000-0000-0000-0000000000bc" && output.identities["team-a"].sponsor == "entra:00000000-0000-0000-0000-000000000011"
    error_message = "identities: ${jsonencode(output.identities)}"
  }
}

# The msgraph provider applies a resource's `retry` to every request, the reads
# that wait for a delete to show included. Graph answers a deleted object's read
# with 404 and the messages below; a retry that matches them makes that wait
# retry until it times out, which left every Agent ID object in place on two
# real destroys. No Graph object of the module may retry on them.
run "delete_waits_are_not_retried_on_not_found" {
  command = plan

  assert {
    condition = alltrue(flatten([
      for r in concat(values(msgraph_resource.blueprint), values(msgraph_resource.blueprint_principal), values(msgraph_resource.agent)) : [
        for re in coalesce(try(r.retry.error_message_regex, null), []) : [
          for m in [
            "Resource '00000000-0000-0000-0000-0000000000b1' does not exist or one of its queried reference-property objects are not present.",
            "404 Not Found",
            "Request_ResourceNotFound",
          ] : !can(regex(re, m))
        ]
      ]
    ]))
    error_message = "a Graph object of the module retries on Graph's not-found answer, so destroy's wait for its delete can never end"
  }
}

# Destroy deletes each object with the provider's own delete, at <url>/<id>,
# which on a real tenant answered 204 (or 200) for all three types and then 404
# on read, so each delete finished in about 10 s. No other delete request is
# sent: a destroy-time action that deleted the blueprint first, at the URL with
# the cast after the key, made the provider's delete get 404 and fail the
# destroy, so the module only forgets that action (`removed`).
run "objects_are_deleted_by_the_provider_alone" {
  command = apply

  assert {
    condition = (
      alltrue([for b in values(msgraph_resource.blueprint) : b.url == "applications/microsoft.graph.agentIdentityBlueprint"]) &&
      alltrue([for p in values(msgraph_resource.blueprint_principal) : p.url == "servicePrincipals/microsoft.graph.agentIdentityBlueprintPrincipal"]) &&
      alltrue([for a in values(msgraph_resource.agent) : a.url == "servicePrincipals/microsoft.graph.agentIdentity"])
    )
    error_message = "the Graph collections the provider creates, reads, and deletes at"
  }
  # The provider's own wait for a blueprint to read as deleted is bounded.
  assert {
    condition     = alltrue([for b in values(msgraph_resource.blueprint) : b.timeouts.delete == "5m"])
    error_message = "the blueprint's delete timeout"
  }
}

run "a_workspace_without_a_sponsor_is_refused" {
  command = plan
  variables {
    sponsors = { team-a = "entra:00000000-0000-0000-0000-000000000011" }
  }
  expect_failures = [var.sponsors]
}

run "a_sponsor_for_an_unknown_workspace_is_refused" {
  command = plan
  variables {
    sponsors = {
      team-a = "entra:00000000-0000-0000-0000-000000000011"
      team-b = "entra:00000000-0000-0000-0000-000000000012"
      team-c = "entra:00000000-0000-0000-0000-000000000013"
    }
  }
  expect_failures = [var.sponsors]
}

# Agent identities and GitHub repositories can't sponsor; Graph refuses service
# principals too, but they can't be told apart from users here.
run "a_sponsor_must_be_an_entra_object_id" {
  command = plan
  variables {
    sponsors = {
      team-a = "entra:agent:00000000-0000-0000-0000-000000000011"
      team-b = "github:1/2"
    }
  }
  expect_failures = [var.sponsors]
}

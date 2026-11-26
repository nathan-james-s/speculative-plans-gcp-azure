# Microsoft Entra Agent ID for cloud agents (research.md R13; docs/spikes/agent-id.md).
#
# Per workspace: one agent identity blueprint, its blueprint principal, and one
# agent identity, all sponsored by the workspace's sponsor. Each agent identity
# gets the Plan API's caller role (so Entra issues it a token for the API) and
# one assignment record: entra:agent:<client id> as a cloud agent in its own
# workspace only, with plan and drift. That is all it can do on the platform; it
# holds no Azure role.
#
# A blueprint per workspace, not one for the deployment: whoever holds a
# blueprint's credential can get tokens for every agent identity of that
# blueprint, so a shared blueprint would let one workspace's agent runtime act
# as another workspace's agent (Principle IV).
#
# There is no azuread resource for these objects, so they are created through
# Microsoft Graph with the msgraph provider, at the type-cast URLs Graph
# documents for creating them (POST /applications/microsoft.graph.
# agentIdentityBlueprint and so on). The provider reads and deletes at
# <url>/<id>; that addressing was proven live with ordinary applications and
# service principals, and for all three agent types on a real tenant
# (2026-11-24): reads, and deletes answered 200 or 204 and then 404 on read.
#
# No credential is created. The blueprint gets one from the adopter for the
# agent runtime (a federated credential, preferably), outside this module, so
# the deployment's state holds no secret and no platform identity has a key.
#
# Graph accepts sponsors when an object is created and through its sponsors
# collection afterwards; it documents no update of the binding. So nothing here
# is ever updated in place: a change to a workspace's sponsor, or to a name,
# replaces that workspace's blueprint, principal, and agent identity (the agent
# gets a new client ID and its runtime a new blueprint to add a credential to).
#
# Each object also ignores changes to its body as Graph returns it: Graph
# returns the tags in another order than they were sent (on a real tenant
# ["purpose=…", "managed-by=…", "app=…"] for ["app=…", "managed-by=…",
# "purpose=…"]), which the provider shows as an update, and an update of a
# blueprint leaves its client ID unknown until apply, which replaced every agent
# identity on each apply. A change the configuration makes still replaces the
# objects, through the terraform_data bodies below.

locals {
  graph    = "https://graph.microsoft.com/v1.0"
  tag_list = [for k, v in var.tags : "${k}=${v}"]

  # Sponsors are bound as directory objects, so a user and a group look alike.
  sponsor_ref = { for ws, s in var.sponsors : ws => "${local.graph}/directoryObjects/${trimprefix(s, "entra:")}" }

  blueprint_bodies = { for ws in var.workspaces : ws => {
    displayName           = "${var.name}-${ws}-blueprint"
    description           = "Cloud agent of workspace ${ws} on the speculative plan platform ${var.name}."
    tags                  = local.tag_list
    "sponsors@odata.bind" = [local.sponsor_ref[ws]]
  } }
}

# ----------------------------------------------------------------- blueprints

resource "terraform_data" "blueprint_body" {
  for_each = var.workspaces
  input    = local.blueprint_bodies[each.key]
}

resource "msgraph_resource" "blueprint" {
  for_each               = var.workspaces
  url                    = "applications/microsoft.graph.agentIdentityBlueprint"
  body                   = local.blueprint_bodies[each.key]
  response_export_values = { client_id = "appId" }

  # The provider deletes it at <url>/<id> and then waits for Graph to read it
  # as gone (on a real tenant: 204, then 404 within 10 s). The wait is bounded
  # well below the provider's default of 30 minutes.
  timeouts {
    delete = "5m"
  }

  lifecycle {
    ignore_changes       = [body]
    replace_triggered_by = [terraform_data.blueprint_body[each.key]]
  }
}

# Earlier versions sent Graph's documented delete of each blueprint
# (DELETE /applications/<id>/microsoft.graph.agentIdentityBlueprint) from a
# destroy-time action before the provider's own delete. On a real tenant that
# made destroy fail: the action deleted the blueprint (204) and the provider's
# delete then got 404, which it reports as an error. The provider's delete
# alone removes a blueprint (204, then 404 on read). The action had been added
# because blueprints outlived a destroy on 2026-11-23; what kept them was the
# retry on "not found" that stalled the agent identities' deletes (see
# blueprint_principal), so destroy never reached them. `removed` drops the
# action from an existing deployment's state without running it: destroying it
# would delete the live blueprints.
removed {
  from = msgraph_resource_action.blueprint_delete

  lifecycle {
    destroy = false
  }
}

# A multi-instance blueprint needs its principal in the tenant before agent
# identities can be created from it.
resource "msgraph_resource" "blueprint_principal" {
  for_each = var.workspaces
  url      = "servicePrincipals/microsoft.graph.agentIdentityBlueprintPrincipal"
  # A blueprint principal is a service principal, which takes tags like any.
  body = {
    appId = msgraph_resource.blueprint[each.key].output.client_id
    tags  = local.tag_list
  }

  # No `retry` on "does not exist" or "not found" (here or on the agent
  # identity): the provider applies it to every request, including the reads
  # that wait for a delete to show, and Graph answers a deleted object's read
  # with 404 "Resource '<id>' does not exist ...". The wait then retried until
  # its 30 minute timeout and failed, which left every agent identity, blueprint
  # principal, and blueprint of a deployment in place on two real destroys. On
  # a real tenant, a blueprint, its principal, and an agent identity created
  # back to back with no wait were each accepted at the first request (201).

  lifecycle {
    ignore_changes       = [body]
    replace_triggered_by = [msgraph_resource.blueprint[each.key].id]
  }
}

# ------------------------------------------------------------ agent identities

locals {
  agent_bodies = { for ws in var.workspaces : ws => {
    displayName              = "${var.name}-${ws}"
    agentIdentityBlueprintId = msgraph_resource.blueprint[ws].output.client_id
    tags                     = local.tag_list
    "sponsors@odata.bind"    = [local.sponsor_ref[ws]]
  } }
}

resource "terraform_data" "agent_body" {
  for_each = var.workspaces
  input    = local.agent_bodies[each.key]
}

resource "msgraph_resource" "agent" {
  for_each = var.workspaces
  url      = "servicePrincipals/microsoft.graph.agentIdentity"
  body     = local.agent_bodies[each.key]
  # An agent identity's client ID is its appId, which Graph sets to its object
  # ID; fall back to the object ID if a response leaves appId out.
  response_export_values = { client_id = "appId || id" }

  # No retry on "not found": see blueprint_principal.

  depends_on = [msgraph_resource.blueprint_principal]

  lifecycle {
    ignore_changes       = [body]
    replace_triggered_by = [terraform_data.agent_body[each.key]]
  }
}

# ---------------------------------------------- access to the Plan API, and only that

# The Plan API's service principal and its caller role come from
# modules/azure-platform, not from a lookup: the principal is created in the
# same apply, and a directory query for it straight after can find nothing for
# minutes (seen on a real tenant: "No service principal found" after 2 minutes).
resource "azuread_app_role_assignment" "caller" {
  for_each            = var.workspaces
  app_role_id         = var.api.caller_role_id
  principal_object_id = msgraph_resource.agent[each.key].id
  resource_object_id  = var.api.object_id
}

# The assignment records. The workspace modules write every other assignment,
# keyed by principal, which isn't known here until the agent identity exists,
# so these are written here, keyed by workspace, in the same layout
# (modules/azure-workspace/records.tf, internal/cloud/azure.RecordStore):
# partition "assignments", row key <PrincipalKey>~<workspace> with ':' and '/'
# escaped as %3A and %2F and then '%' as !25, data base64 JSON in D0.
locals {
  assignments = { for ws in var.workspaces : ws => {
    principal   = "entra:agent:${lower(msgraph_resource.agent[ws].output.client_id)}"
    caller_type = "cloud_agent"
    workspace   = ws
    operations  = ["plan", "drift"]
    quota       = null
  } }
}

resource "terraform_data" "records_ready" {
  input = var.records.ready
}

resource "azurerm_storage_table_entity" "assignment" {
  for_each         = var.workspaces
  storage_table_id = var.records.table_id
  partition_key    = "assignments"
  row_key = replace(
    "${replace(replace(replace(local.assignments[each.key].principal, "%", "%25"), ":", "%3A"), "/", "%2F")}~${each.key}",
    "%", "!25",
  )
  entity = { D0 = base64encode(jsonencode(local.assignments[each.key])) }

  depends_on = [terraform_data.records_ready]
}

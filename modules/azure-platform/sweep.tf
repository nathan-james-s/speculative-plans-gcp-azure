# The sweep trigger. The Plan API finalizes runs nobody read and prunes old
# records in a sweep (internal/api/sweep.go). It sweeps every minute while a
# replica is alive, but the API scales to zero, so a Consumption Logic App calls
# POST <api_url>/internal/sweep every sweep_interval_minutes.
#
# The Logic App signs in with a user-assigned managed identity of its own, for
# the API (audience api://<API client id>). That identity holds the API's caller
# app role, which only lets it get a token, and no Azure role at all. The API
# lets it start a sweep and nothing else (SPECPLAN_SWEEP_PRINCIPALS); it has no
# assignment, so every other request is refused.
#
# Chosen over keeping one API replica up for a minute every 15 minutes with a
# KEDA cron rule: that costs about 86,400 vCPU-seconds and 172,800 GiB-seconds a
# month (half the subscription's free Container Apps grant, shared with the
# runners; about 2.60 USD a month past it), and an in-process sweep may not run
# before the replica scales in. The Logic App runs two built-in actions a run
# (trigger and HTTP call): 2,880 runs and 5,760 actions a month at 15 minutes;
# the first 4,000 are free and the rest cost 0.000025 USD each, about 0.05 USD a
# month (Azure retail prices, East US, November 2026). It has no fixed charge.
#
# It calls the API over its public ingress, so with api_allowed_cidrs the
# ingress also allows the workflow's outbound addresses (api.tf).

resource "azurerm_user_assigned_identity" "sweep" {
  name                = "id-${var.name}-sweep"
  resource_group_name = azurerm_resource_group.platform.name
  location            = azurerm_resource_group.platform.location
  tags                = var.tags
}

resource "azurerm_logic_app_workflow" "sweep" {
  name                = "logic-${var.name}-sweep"
  resource_group_name = azurerm_resource_group.platform.name
  location            = azurerm_resource_group.platform.location
  tags                = var.tags

  identity {
    type         = "UserAssigned"
    identity_ids = [azurerm_user_assigned_identity.sweep.id]
  }
}

resource "azurerm_logic_app_trigger_recurrence" "sweep" {
  name         = "schedule"
  logic_app_id = azurerm_logic_app_workflow.sweep.id
  frequency    = "Minute"
  interval     = var.sweep_interval_minutes
}

resource "azurerm_logic_app_action_custom" "sweep" {
  name         = "sweep"
  logic_app_id = azurerm_logic_app_workflow.sweep.id
  body = jsonencode({
    type = "Http"
    inputs = {
      method = "POST"
      uri    = "${local.api_url}/internal/sweep"
      authentication = {
        type     = "ManagedServiceIdentity"
        identity = azurerm_user_assigned_identity.sweep.id
        audience = local.api_audience
      }
    }
    runAfter = {}
  })
}

# Only the caller role: without it, Entra issues no token for the API
# (app_role_assignment_required).
resource "azuread_app_role_assignment" "sweep" {
  app_role_id         = random_uuid.role_caller.result
  principal_object_id = azurerm_user_assigned_identity.sweep.principal_id
  resource_object_id  = azuread_service_principal.api.object_id
}

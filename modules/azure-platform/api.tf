# Logs leave the environment through diagnostic settings (azure-monitor), so
# that they can go to two workspaces: everything to the platform workspace,
# and the API's audit lines to the audit workspace (monitoring.tf). A new
# subscription allows one environment, so the API and the runner jobs share it.
resource "azurerm_container_app_environment" "platform" {
  name                = "cae-${var.name}"
  resource_group_name = azurerm_resource_group.platform.name
  location            = azurerm_resource_group.platform.location
  logs_destination    = "azure-monitor"
  # Consumption only and no custom network: no fixed charge (R16). Private
  # endpoints and planned maintenance would add an hourly management charge.
  # Azure creates every environment with this profile; declaring it keeps
  # plans clean.
  workload_profile {
    name                  = "Consumption"
    workload_profile_type = "Consumption"
  }
  # Hardened profile: the environment's own subnet, whose traffic leaves only
  # through the egress proxy and the Storage and Key Vault service endpoints
  # (modules/azure-hardened). Fixed at creation: changing profile replaces the
  # environment. Null (no custom network) on minimal.
  infrastructure_subnet_id = var.network == null ? null : var.network.subnet_id
  tags                     = var.tags

  lifecycle {
    precondition {
      condition     = (var.profile == "hardened") == (var.network != null)
      error_message = "The hardened profile needs network (from modules/azure-hardened), and only the hardened profile takes it."
    }
  }
}

resource "azurerm_user_assigned_identity" "api" {
  name                = "id-${var.name}-api"
  resource_group_name = azurerm_resource_group.platform.name
  location            = azurerm_resource_group.platform.location
  tags                = var.tags
}

# The API's least-privilege roles: platform blobs, the records table, and
# sending to dispatch queues. No Key Vault access: the API never reads
# third-party credentials.
resource "azurerm_role_assignment" "api" {
  for_each = {
    blobs   = [azurerm_storage_container.platform.id, "Storage Blob Data Contributor"]
    records = [azurerm_storage_table.records.id, "Storage Table Data Contributor"]
    queues  = [azurerm_storage_account.platform.id, "Storage Queue Data Message Sender"]
  }
  scope                = each.value[0]
  role_definition_name = each.value[1]
  principal_id         = azurerm_user_assigned_identity.api.principal_id
  principal_type       = "ServicePrincipal"
}

# Pull the API image from a private registry in the adopter's subscription as
# the API's identity (AcrPull: pull only). The wait is because the app's first
# revision pulls at once, and a new role assignment takes a while to apply.
resource "azurerm_role_assignment" "api_image_pull" {
  count                = local.private_registry ? 1 : 0
  scope                = local.registry.id
  role_definition_name = "AcrPull"
  principal_id         = azurerm_user_assigned_identity.api.principal_id
  principal_type       = "ServicePrincipal"
}

resource "time_sleep" "api_image_pull" {
  count           = local.private_registry ? 1 : 0
  create_duration = "60s"
  triggers = {
    role = azurerm_role_assignment.api_image_pull[0].id
  }
}

locals {
  api_app_name = "ca-${var.name}-api"
  api_url      = "https://${local.api_app_name}.${azurerm_container_app_environment.platform.default_domain}"
  api_audience = "api://${azuread_application.api.client_id}"

  # api_allowed_cidrs makes the ingress refuse every other address, and the
  # sweep's Logic App (sweep.tf) calls the API over that same public ingress.
  # Its HTTP action leaves from the Logic Apps outbound addresses of the
  # region, which the workflow resource reports, so they are allowed too;
  # otherwise unread runs would never be finished and retention would stop.
  # Those addresses are shared by every Logic App in the region: they pass the
  # address filter, and like any caller still need a token the API accepts.
  # Empty api_allowed_cidrs keeps the ingress open to all, with no rule.
  api_ingress_allowed = length(var.api_allowed_cidrs) == 0 ? [] : concat(
    [for i, c in var.api_allowed_cidrs : { name = "allow-${i}", range = c }],
    [for i, a in azurerm_logic_app_workflow.sweep.workflow_outbound_ip_addresses : {
      name  = "sweep-${i}"
      range = strcontains(a, "/") ? a : "${a}/32"
    }],
  )

  issuers = concat(
    [{
      issuer    = "https://login.microsoftonline.com/${var.tenant_id}/v2.0"
      audiences = [azuread_application.api.client_id, local.api_audience]
      kind      = "entra"
    }],
    var.github_issuer_enabled ? [{
      issuer    = "https://token.actions.githubusercontent.com"
      audiences = [local.api_audience]
      kind      = "github"
    }] : [],
  )

  stores = {
    blobs        = "${azurerm_storage_account.platform.primary_blob_endpoint}${azurerm_storage_container.platform.name}"
    records      = "${azurerm_storage_account.platform.primary_table_endpoint}${azurerm_storage_table.records.name}"
    dispatch     = trimsuffix(azurerm_storage_account.platform.primary_queue_endpoint, "/")
    secrets      = trimsuffix(azurerm_key_vault.platform.vault_uri, "/")
    tenant       = var.tenant_id
    subscription = var.subscription_id
  }

  api_env = {
    SPECPLAN_HOST                     = "azure"
    SPECPLAN_PROFILE                  = var.profile
    SPECPLAN_LISTEN                   = ":8080"
    SPECPLAN_PUBLIC_URL               = local.api_url
    SPECPLAN_STORES                   = jsonencode(merge({ for k, v in local.stores : k => v if k != "secrets" }, { identity = azurerm_user_assigned_identity.api.client_id }))
    SPECPLAN_CATALOG                  = jsonencode(var.catalog)
    SPECPLAN_ISSUERS                  = jsonencode(local.issuers)
    SPECPLAN_AGENT_CLIENT_IDS         = azuread_application.client["agent"].client_id
    SPECPLAN_ADMINS                   = join(",", var.admins)
    SPECPLAN_RATE_REQUESTS_PER_MINUTE = tostring(var.rate_limits.requests_per_minute)
    SPECPLAN_RATE_MAX_CONCURRENT_RUNS = tostring(var.rate_limits.max_concurrent_runs)
    # internal/config Limits.ServiceMaxConcurrentPerWorkspace.
    SPECPLAN_SERVICE_MAX_CONCURRENT_PER_WORKSPACE = tostring(var.rate_limits.service_max_concurrent_per_workspace)
    SPECPLAN_RETENTION_OUTPUT_DAYS                = tostring(var.retention.output_days)
    SPECPLAN_RETENTION_AUDIT_DAYS                 = tostring(var.retention.audit_days)
    # The sweep trigger's identity (sweep.tf), the only caller besides admins
    # that may start a sweep.
    SPECPLAN_SWEEP_PRINCIPALS = "entra:${lower(azurerm_user_assigned_identity.sweep.principal_id)}"
    # How many proxies append to X-Forwarded-For in front of the API: the
    # client address the per-address limit keys on is that many entries from
    # the right (internal/api, clientAddr; variables.tf says why 1).
    SPECPLAN_TRUSTED_PROXY_HOPS = tostring(var.trusted_proxy_hops)
    AZURE_CLIENT_ID             = azurerm_user_assigned_identity.api.client_id
  }
}

resource "azurerm_container_app" "api" {
  name                         = local.api_app_name
  resource_group_name          = azurerm_resource_group.platform.name
  container_app_environment_id = azurerm_container_app_environment.platform.id
  revision_mode                = "Single"
  workload_profile_name        = "Consumption"
  tags                         = var.tags

  identity {
    type         = "UserAssigned"
    identity_ids = [azurerm_user_assigned_identity.api.id]
  }

  dynamic "registry" {
    for_each = local.private_registry ? [local.registry] : []
    content {
      server   = registry.value.server
      identity = azurerm_user_assigned_identity.api.id
    }
  }

  ingress {
    external_enabled = true
    target_port      = 8080
    transport        = "auto"
    traffic_weight {
      latest_revision = true
      percentage      = 100
    }
    # Free on Consumption with no custom network (spike T116).
    dynamic "ip_security_restriction" {
      for_each = local.api_ingress_allowed
      content {
        name             = ip_security_restriction.value.name
        action           = "Allow"
        ip_address_range = ip_security_restriction.value.range
      }
    }
  }

  template {
    min_replicas = 0
    max_replicas = var.api_max_instances

    container {
      name   = "planapi"
      image  = local.images.planapi
      cpu    = 0.5
      memory = "1Gi"

      dynamic "env" {
        for_each = local.api_env
        content {
          name  = env.key
          value = env.value
        }
      }
    }
  }

  depends_on = [azurerm_role_assignment.api, time_sleep.api_image_pull]
}

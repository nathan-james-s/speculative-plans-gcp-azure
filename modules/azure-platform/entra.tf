# Sign-in (R12, R31). One API application and two public clients: the CLI, and
# a second client local agents use so their tokens are distinguishable. All are
# single-tenant, have no client secret or certificate, and are owned by the
# deployer, which needs only Application.ReadWrite.OwnedBy.

resource "random_uuid" "scope_access" {}
resource "random_uuid" "role_caller" {}

resource "azuread_application" "api" {
  display_name     = "${var.name}-api"
  owners           = [local.deployer_object_id]
  sign_in_audience = "AzureADMyOrg"
  tags             = [for k, v in var.tags : "${k}=${v}"]

  api {
    # v2 tokens for every caller, including managed identities, so the API
    # trusts a single issuer.
    requested_access_token_version = 2

    oauth2_permission_scope {
      id                         = random_uuid.scope_access.result
      value                      = "access_as_user"
      type                       = "User"
      enabled                    = true
      admin_consent_display_name = "Run speculative plans"
      admin_consent_description  = "Submit read-only plans to the speculative plan platform as the signed-in user."
      user_consent_display_name  = "Run speculative plans"
      user_consent_description   = "Submit read-only plans to the speculative plan platform as you."
    }
  }

  # Optional claims in the API's access tokens. internal/auth/entra.go tells an
  # Entra agent identity's token from a developer's only by these: idtyp (app or
  # user) and the actor and subject facets xms_act_fct and xms_sub_fct. Without
  # them an agent token looks like an ordinary one.
  optional_claims {
    access_token {
      name = "idtyp"
    }
    access_token {
      name = "xms_act_fct"
    }
    access_token {
      name = "xms_sub_fct"
    }
  }

  app_role {
    id                   = random_uuid.role_caller.result
    value                = "caller"
    display_name         = "Caller"
    description          = "May get a token for the Plan API. What a caller may plan is decided by the platform's assignments."
    allowed_member_types = ["User", "Application"]
    enabled              = true
  }

  lifecycle {
    ignore_changes = [identifier_uris] # set by msgraph_update_resource.api below
  }
}

# Assignment is required: only principals assigned the caller role get tokens.
resource "azuread_service_principal" "api" {
  client_id                    = azuread_application.api.client_id
  owners                       = [local.deployer_object_id]
  app_role_assignment_required = true
  # Entra tags are plain strings: the deployment's tags as key=value, as on
  # the applications.
  tags = [for k, v in var.tags : "${k}=${v}"]
}

resource "azuread_app_role_assignment" "callers" {
  for_each            = toset(var.api_callers)
  app_role_id         = random_uuid.role_caller.result
  principal_object_id = each.key
  resource_object_id  = azuread_service_principal.api.object_id
}

locals {
  public_clients = {
    cli   = "${var.name}-cli"
    agent = "${var.name}-agent"
  }
}

resource "azuread_application" "client" {
  for_each         = local.public_clients
  display_name     = each.value
  owners           = [local.deployer_object_id]
  sign_in_audience = "AzureADMyOrg"
  tags             = [for k, v in var.tags : "${k}=${v}"]
  # Device-code sign-in needs public client flows; browser sign-in with PKCE on
  # a loopback redirect does not.
  fallback_public_client_enabled = var.enable_device_code_login

  # Loopback redirects for browser sign-in with PKCE. Entra ignores the port of a
  # loopback redirect. The CLI listens on 127.0.0.1 and sends that form;
  # http://localhost stays for clients that use the name.
  public_client {
    redirect_uris = ["http://127.0.0.1", "http://localhost"]
  }

  required_resource_access {
    resource_app_id = azuread_application.api.client_id
    resource_access {
      id   = random_uuid.scope_access.result
      type = "Scope"
    }
  }
}

resource "azuread_service_principal" "client" {
  for_each  = local.public_clients
  client_id = azuread_application.client[each.key].client_id
  owners    = [local.deployer_object_id]
  tags      = [for k, v in var.tags : "${k}=${v}"]
}

# The API's identifier URI (api://<client id>, which needs the client ID, so it
# can't be set when the application is created) and the pre-authorized clients
# (so users are never asked to consent), in one PATCH of the API application.
#
# Destroy writes nothing here: the settings go with the application. They used
# to be azuread_application_identifier_uri and one
# azuread_application_pre_authorized per client, and each of those PATCHes the
# application again on destroy while the clients and service principals are
# being deleted. Entra answered such PATCHes with 404 "Resource
# 'Application_<id>' does not exist" (seen for both kinds), Terraform then kept
# the applications they depend on, and the destroy never finished. The
# per-client resources also read, changed, and wrote back the same list, which
# Entra's eventually consistent reads made fail on apply as well.
#
# It runs after the service principals exist, so no other write to these
# applications is in flight.
locals {
  api_settings = {
    identifierUris = ["api://${azuread_application.api.client_id}"]
    api = {
      preAuthorizedApplications = [for k in sort(keys(local.public_clients)) : {
        appId                  = azuread_application.client[k].client_id
        delegatedPermissionIds = [random_uuid.scope_access.result]
      }]
    }
  }
}

# Graph keeps preAuthorizedApplications in an order of its own, not the order
# written, so comparing the list read back with the body would plan an update
# forever. The body's drift is ignored instead, and any change to what the body
# is made of (this record) writes it again.
resource "terraform_data" "api_settings" {
  input = local.api_settings
}

resource "msgraph_update_resource" "api" {
  url  = "applications/${azuread_application.api.object_id}"
  body = local.api_settings

  # A new application can be missing for a short while from the replica that
  # serves the PATCH.
  retry = {
    error_message_regex = ["does not exist or one of its queried reference-property objects are not present"]
  }

  lifecycle {
    ignore_changes       = [body]
    replace_triggered_by = [terraform_data.api_settings]
  }

  depends_on = [azuread_service_principal.api, azuread_service_principal.client]
}

# Deployments made before: forget the old resources without deleting what they
# set, which the resource above now owns.
removed {
  from = azuread_application_identifier_uri.api
  lifecycle {
    destroy = false
  }
}

removed {
  from = azuread_application_pre_authorized.client
  lifecycle {
    destroy = false
  }
}

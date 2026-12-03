# One workspace: one read-only identity, one runner job, one dispatch queue
# (Principle IV). Every role a plan identity holds is in this file, so reviewing
# it reviews every permission a plan identity can have.

locals {
  c = "Microsoft.Storage/storageAccounts/blobServices/containers"

  azurerm_locations = [for l in var.config.state_locations : l if l.backend == "azurerm"]

  # State in another subscription (a location with a subscription_id other
  # than the platform's): this module has no rights there and grants nothing
  # for it. deploy/crosssub/azure-state, applied by that subscription's owner,
  # grants the same role and condition (the external_state output). The runner
  # and the API treat the location as any other: an account name is unique
  # across Azure, and Blob Storage is reached by name.
  local_azurerm_locations    = [for l in local.azurerm_locations : l if l.subscription_id == null || lower(coalesce(l.subscription_id, "-")) == lower(var.subscription_id)]
  external_azurerm_locations = [for l in local.azurerm_locations : l if !(l.subscription_id == null || lower(coalesce(l.subscription_id, "-")) == lower(var.subscription_id))]

  state_accounts = toset([for l in local.local_azurerm_locations : l.account])

  # A read scope is a subscription (its GUID, or its path) or a resource group:
  # var.config's validation refuses anything else.
  read_scopes = [for s in var.config.read_scopes :
    can(regex("^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$", s)) ? "/subscriptions/${lower(s)}" : s
  ]

  # Shared containers: each workspace may own one prefix of a container,
  # and the ABAC condition on its state role keeps it inside that prefix. Two
  # locations overlap when they are in the same container and one prefix starts
  # with the other (an empty prefix is the whole container); an overlap would let
  # this identity read another workspace's state, so it is refused at plan time.
  # The platform's own storage account is never a state location: a reader
  # role on its platform container (whole, or under ws/) would let this
  # workspace's runner read other runs' inputs and output. deploy/azure refuses
  # the account's name pattern at plan time; this checks its real name.
  platform_account_locations = [for l in local.azurerm_locations : "${l.account}/${l.container}" if lower(l.account) == lower(var.platform.storage_account_name)]

  overlaps = distinct(flatten([for l in local.azurerm_locations : [
    for o in var.other_state_locations : "${o.workspace} (${o.account}/${o.container}/${o.prefix})"
    if o.workspace != var.workspace && o.account == l.account && o.container == l.container &&
    (startswith(l.prefix, o.prefix) || startswith(o.prefix, l.prefix))
  ]]))
}

# The extra_read_actions rule, checked here too because this module grants
# them: deploy/azure refuses the same actions with the same rule.
module "read_actions" {
  source  = "../read-actions"
  host    = "azure"
  actions = var.config.extra_read_actions
}

resource "azurerm_user_assigned_identity" "runner" {
  name                = "id-${var.name}-ws-${var.workspace}"
  resource_group_name = var.platform.resource_group_name
  location            = var.platform.location
  tags                = merge(var.tags, { workspace = var.workspace })

  lifecycle {
    precondition {
      condition     = length(local.platform_account_locations) == 0
      error_message = "Workspace ${var.workspace}: ${join(", ", local.platform_account_locations)} is in the platform's own storage account, which holds every run's inputs and output. State must be in a storage account of its own."
    }
    precondition {
      condition     = length(local.overlaps) == 0
      error_message = "Workspace ${var.workspace}: its state locations overlap those of ${join(", ", local.overlaps)}. Give each workspace its own container or a prefix that neither starts nor is started by another's."
    }
    precondition {
      condition     = length(module.read_actions.refused) == 0
      error_message = "Workspace ${var.workspace}: extra_read_actions may only be ${module.read_actions.message}. Refused: ${join(", ", module.read_actions.refused)}."
    }
  }
}

resource "azurerm_storage_queue" "dispatch" {
  name               = local.queue_name
  storage_account_id = var.platform.storage_account_id
}

# --- Platform access -------------------------------------------------------

# Receive and delete its own dispatch messages (Message Processor), and let the
# job's scaler, which uses the same identity, read the queue's properties
# (Reader: with Message Processor alone the scaler gets 403 and never starts an
# execution: docs/spikes/azure-job-scaler.md). Both on this one queue only.
resource "azurerm_role_assignment" "dispatch" {
  for_each             = toset(["Storage Queue Data Message Processor", "Storage Queue Data Reader"])
  scope                = azurerm_storage_queue.dispatch.id
  role_definition_name = each.key
  principal_id         = azurerm_user_assigned_identity.runner.principal_id
  principal_type       = "ServicePrincipal"
}

# Platform blobs: read only under ws/<workspace>/, create only under
# ws/<workspace>/runs/*/out/. The role has no write or delete action, so an
# existing blob can't be overwritten or removed. No other prefix, including the
# shared content/ uploads, is readable. Listing is denied (a list request has no
# blob path, so the condition fails).
#
# Azure's create action (blobs/add/action) also authorizes Append Block, so a
# runner could create an append blob and append to it afterwards (seen on a
# real deployment). No condition attribute names the blob type, so the create
# action is allowed only as the Blob.Write.WithTagHeaders suboperation, which
# Azure documents for Put Blob, Put Block List, and Copy Blob and not for
# Append Block. A real deployment showed what that does: a Put Blob without
# tags (every object a runner writes) is allowed, and Append Block is refused,
# so an append blob a runner creates stays empty.
resource "azurerm_role_assignment" "platform_blobs" {
  scope              = "${var.platform.storage_account_id}/blobServices/default/containers/${var.platform.platform_container_name}"
  role_definition_id = var.platform.runner_blob_role_definition_id
  principal_id       = azurerm_user_assigned_identity.runner.principal_id
  principal_type     = "ServicePrincipal"
  description        = "Runner for ${var.workspace}: own prefix, create-only output"
  condition_version  = "2.0"
  condition          = <<-EOT
    (
     (
      !(ActionMatches{'${local.c}/blobs/read'})
     )
     OR
     (
      @Resource[${local.c}:name] StringEquals '${var.platform.platform_container_name}'
      AND
      @Resource[${local.c}/blobs:path] StringStartsWith 'ws/${var.workspace}/'
     )
    )
    AND
    (
     (
      !(ActionMatches{'${local.c}/blobs/add/action'})
     )
     OR
     (
      @Resource[${local.c}:name] StringEquals '${var.platform.platform_container_name}'
      AND
      @Resource[${local.c}/blobs:path] StringLike 'ws/${var.workspace}/runs/*/out/*'
     )
    )
    AND
    (
     (
      !(ActionMatches{'${local.c}/blobs/add/action'} AND NOT SubOperationMatches{'Blob.Write.WithTagHeaders'})
     )
    )
  EOT
}

# The adopter's plan policy archive, when the deployment has one
# (plan_policy_bundle.source = "archive"): a role with blob read only, and a
# condition naming the one blob. No list (a list request names no blob, so the
# condition fails), no write, no add, no delete. The runner checks the
# archive's SHA-256 before using it.
resource "azurerm_role_assignment" "policy_archive" {
  count              = var.plan_policy_archive == null ? 0 : 1
  scope              = "${var.platform.storage_account_id}/blobServices/default/containers/${var.platform.platform_container_name}"
  role_definition_id = var.plan_policy_archive.reader_role_definition_id
  principal_id       = azurerm_user_assigned_identity.runner.principal_id
  principal_type     = "ServicePrincipal"
  description        = "Runner for ${var.workspace}: read the plan policy archive, nothing else"
  condition_version  = "2.0"
  condition          = <<-EOT
    (
     (
      !(ActionMatches{'${local.c}/blobs/read'})
     )
     OR
     (
      @Resource[${local.c}:name] StringEquals '${var.platform.platform_container_name}'
      AND
      @Resource[${local.c}/blobs:path] StringEquals '${var.plan_policy_archive.key}'
     )
    )
  EOT
}

# Pull the runner image from a private registry (AcrPull: pull only, no push,
# no delete). Only when the deployment uses one. The job starts executions as
# this identity, so it is the one that pulls.
resource "azurerm_role_assignment" "image_pull" {
  count                = var.image_registry == null ? 0 : 1
  scope                = var.image_registry.id
  role_definition_name = "AcrPull"
  principal_id         = azurerm_user_assigned_identity.runner.principal_id
  principal_type       = "ServicePrincipal"
}

# No role on the records table, at all (FR-049, R28).

# Third-party credentials: Secrets User on each mapped secret only (FR-050).
resource "azurerm_role_assignment" "secrets" {
  for_each             = toset(values(var.config.third_party_credentials))
  scope                = var.platform.secret_ids[each.key]
  role_definition_name = "Key Vault Secrets User"
  principal_id         = azurerm_user_assigned_identity.runner.principal_id
  principal_type       = "ServicePrincipal"
}

# --- State access (read only) ------------------------------------------------

# State accounts in the deploying subscription are looked up here. A location
# in another subscription names it (subscription_id) and is granted by
# deploy/crosssub/azure-state instead.
data "azurerm_resources" "state_account" {
  for_each = local.state_accounts
  type     = "Microsoft.Storage/storageAccounts"
  name     = each.key
}

locals {
  state_account_ids = { for a, d in data.azurerm_resources.state_account : a => try(d.resources[0].id, null) }

  # The scope of each state grant below, by its key. An account that can't be
  # found has no ID. A normal plan refuses it (the grant's precondition, which
  # is checked before the scope is worked out), but `destroy` first refreshes
  # with every precondition turned into a warning and works out the grant's
  # arguments anyway: there the scope must still be a string, or a platform
  # whose state account was deleted first can't be destroyed. The stand-in is
  # never sent to Azure: a plan that would create or replace the grant stops at
  # the precondition, and destroy deletes the grant by its own ID.
  state_scopes = { for l in local.local_azurerm_locations : "${l.account}/${l.container}/${l.prefix}" => (
    local.state_account_ids[l.account] == null
    ? "state-account-not-found/${l.account}/blobServices/default/containers/${l.container}"
    : "${local.state_account_ids[l.account]}/blobServices/default/containers/${l.container}"
  ) }
}

# The role and condition of every state grant (modules/azure-state-read),
# shared with deploy/crosssub/azure-state.
module "state_read" {
  source   = "../azure-state-read"
  prefixes = [for l in local.azurerm_locations : l.prefix]
}

# Storage Blob Data Reader has blobs/read only: no lease (which needs
# blobs/write), no write, no delete, so no lock and no state write (R18,
# Principle I). A location with a prefix adds an ABAC condition: blob reads
# under the prefix, and lists only with a request prefix under it (`tofu init`
# lists blobs: docs/spikes/azure-readonly-plan.md).
resource "azurerm_role_assignment" "state" {
  for_each = { for l in local.local_azurerm_locations : "${l.account}/${l.container}/${l.prefix}" => l }

  scope                = local.state_scopes[each.key]
  role_definition_name = module.state_read.role
  principal_id         = azurerm_user_assigned_identity.runner.principal_id
  principal_type       = "ServicePrincipal"
  condition_version    = each.value.prefix == "" ? null : "2.0"
  condition            = module.state_read.conditions[each.value.prefix]

  lifecycle {
    precondition {
      condition     = local.state_account_ids[each.value.account] != null
      error_message = "State storage account ${each.value.account} was not found in this subscription (${var.subscription_id}). Create the account here first, or, if it is in another subscription, set the location's subscription_id and have that subscription's owner apply deploy/crosssub/azure-state."
    }
  }
}

# --- Refresh access (read only) ---------------------------------------------

# The platform's own resource group holds both Log Analytics workspaces (every
# workspace's runner logs, and the audit copy), the sweep Logic App's run
# history, and the runner jobs' execution history. Built-in Reader (*/read)
# reads all of them: query/read and listKeys/read on a Log Analytics workspace
# are /read actions, as are Logic App run and trigger history and Container Apps
# job executions and detectors. So:
#
# - a read scope that is the platform's resource group is refused: nothing an
#   adopter plans lives there;
# - a read scope that contains it (the platform's subscription) gets a custom
#   role instead of Reader: Reader's actions minus those that expose platform
#   data (local.platform_data_actions). NotActions subtract from this role
#   only; they deny nothing. Another role holding one of those actions at an
#   overlapping scope would grant it again, so extra_read_actions that match
#   one are refused below, and this module grants this identity no other role
#   in the platform's resource group that has any of them.
#
# Any other scope (another subscription, or a resource group other than the
# platform's) gets Reader, as before. docs/decisions.md records the choice and
# what Reader still shows (resource names and settings, role assignments, the
# activity log).
locals {
  platform_subscription_scope = "/subscriptions/${lower(var.subscription_id)}"
  platform_resource_group_id  = lower("${local.platform_subscription_scope}/resourceGroups/${var.platform.resource_group_name}")

  platform_rg_read_scopes   = [for s in local.read_scopes : s if lower(s) == local.platform_resource_group_id]
  containing_read_scopes    = [for s in local.read_scopes : s if lower(s) == local.platform_subscription_scope]
  ordinary_reader_scopes    = [for s in local.read_scopes : s if !contains(local.platform_rg_read_scopes, s) && !contains(local.containing_read_scopes, s)]
  scoped_reader_role_needed = length(local.containing_read_scopes) > 0

  # What Reader grants in the platform's resource group that exposes platform
  # data (Azure resource provider operations, read 2026-11-22). Wildcards, so
  # that a per-table action (query/<Table>/read, logs/<Table>/read) or one
  # Azure adds later under the same path is covered too.
  platform_data_actions = [
    # Log Analytics: queries (workspace and per table), the old search API,
    # the workspace's shared keys (listKeys/read and sharedKeys/read are both
    # /read actions), and Service Map data.
    "Microsoft.OperationalInsights/workspaces/query/*",
    "Microsoft.OperationalInsights/workspaces/search/*",
    "Microsoft.OperationalInsights/workspaces/sharedKeys/*",
    "Microsoft.OperationalInsights/workspaces/listKeys/*",
    "Microsoft.OperationalInsights/workspaces/features/*",
    # Resource-context log queries: the environment's console logs read
    # through the environment's own scope, not the workspace's.
    "Microsoft.Insights/logs/*",
    # The sweep Logic App's run history: each action's inputs and outputs, and
    # the links to their content.
    "Microsoft.Logic/workflows/runs/*",
    "Microsoft.Logic/workflows/triggers/histories/*",
    # Container Apps job execution history and the diagnostics detectors, which
    # can show console output.
    "Microsoft.App/jobs/execution/*",
    "Microsoft.App/jobs/executions/*",
    "Microsoft.App/jobs/detectors/*",
    "Microsoft.App/containerApps/detectors/*",
    "Microsoft.App/managedEnvironments/detectors/*",
  ]
  platform_data_action_regex = [for p in local.platform_data_actions : "^${replace(replace(lower(p), ".", "\\."), "*", ".*")}$"]

  # extra_read_actions that would give back one of those actions where the
  # custom role takes it away.
  extra_actions_on_platform_data = local.scoped_reader_role_needed ? [
    for a in var.config.extra_read_actions : a if anytrue([for r in local.platform_data_action_regex : can(regex(r, lower(a)))])
  ] : []
}

resource "terraform_data" "read_scopes" {
  input = local.read_scopes

  lifecycle {
    precondition {
      condition     = length(local.platform_rg_read_scopes) == 0
      error_message = "Workspace ${var.workspace}: read scope ${join(", ", local.platform_rg_read_scopes)} is the platform's own resource group, which holds every workspace's runner logs, the audit log copy, and the runners' and sweep's run history. Nothing a workspace plans lives there; remove it from read_scopes."
    }
    precondition {
      condition     = length(local.extra_actions_on_platform_data) == 0
      error_message = "Workspace ${var.workspace}: read scope ${join(", ", local.containing_read_scopes)} contains the platform's resource group, where these extra_read_actions would read platform logs, keys, or run history: ${join(", ", local.extra_actions_on_platform_data)}. Remove them, or grant them on a narrower scope in another resource group."
    }
  }
}

resource "azurerm_role_assignment" "reader" {
  for_each             = toset(local.ordinary_reader_scopes)
  scope                = each.key
  role_definition_name = "Reader"
  principal_id         = azurerm_user_assigned_identity.runner.principal_id
  principal_type       = "ServicePrincipal"

  depends_on = [terraform_data.read_scopes]
}

# Reader's reach minus local.platform_data_actions, for read scopes that contain
# the platform's resource group. A custom role is defined at subscription scope
# (nothing above it), and only the platform's subscription can contain the
# platform's resource group.
resource "azurerm_role_definition" "scoped_reader" {
  count       = local.scoped_reader_role_needed ? 1 : 0
  name        = "${var.name}-plan-scoped-reader-${var.workspace}-${var.platform.suffix}"
  scope       = local.platform_subscription_scope
  description = "Reader for the ${var.workspace} plan identity in the subscription that holds the speculative plan platform, without the actions that read the platform's logs, keys, and run history."
  permissions {
    actions     = ["*/read"]
    not_actions = local.platform_data_actions
  }
  assignable_scopes = local.containing_read_scopes

  depends_on = [terraform_data.read_scopes]
}

resource "azurerm_role_assignment" "scoped_reader" {
  for_each           = toset(local.containing_read_scopes)
  scope              = each.key
  role_definition_id = azurerm_role_definition.scoped_reader[0].role_definition_resource_id
  principal_id       = azurerm_user_assigned_identity.runner.principal_id
  principal_type     = "ServicePrincipal"
}

# Extra read actions an admin chose (R27), off by default. Only what
# modules/read-actions accepts: /read actions and its short list of list
# actions that return no credential. Key-listing and SAS actions are refused,
# because a storage account key or SAS can write state (Principle I).
resource "azurerm_role_definition" "plan_reader" {
  count       = length(var.config.extra_read_actions) > 0 && length(local.read_scopes) > 0 ? 1 : 0
  name        = "${var.name}-plan-reader-${var.workspace}-${var.platform.suffix}"
  scope       = "/subscriptions/${var.subscription_id}"
  description = "Extra read actions for the ${var.workspace} plan identity, chosen by an admin."
  permissions {
    actions = var.config.extra_read_actions
  }
  assignable_scopes = local.read_scopes
}

resource "azurerm_role_assignment" "plan_reader" {
  for_each           = length(azurerm_role_definition.plan_reader) > 0 ? toset(local.read_scopes) : toset([])
  scope              = each.key
  role_definition_id = azurerm_role_definition.plan_reader[0].role_definition_resource_id
  principal_id       = azurerm_user_assigned_identity.runner.principal_id
  principal_type     = "ServicePrincipal"
}

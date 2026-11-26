# The rule for extra_read_actions (FR-010, FR-012): which permissions an admin
# may add to a workspace's plan identity. It is an allowlist. Anything it does
# not accept is refused at plan time, by the roots and by the workspace modules.
#
# The rule itself is data, in rules.json, so that the permission drift check
# (tests/conformance/permcheck, ReadActionAllowed) applies the same one to a live
# deployment. permcheck's tests read rules.json and fail if its copy differs.
#
# Azure: control-plane actions ending in /read, with no wildcards, plus the
# actions named in list_actions. That list is empty: every list action the
# azurerm provider calls during refresh returns a credential or settings that
# can carry one (storageAccounts/listKeys, listAccountSas, listServiceSas,
# sites/config/list, Redis and Cosmos DB listKeys, cluster credentials), and a
# storage account key can write state. Note that Reader, which every plan
# identity already holds on its read scopes, grants */read: on Azure an extra
# /read action adds nothing Reader does not.
#
# GCP: service.resource.verb where the verb is exactly one of verbs (get, list,
# getIamPolicy), and the permission starts with none of refused_prefixes. The
# verb rule refuses everything that writes, runs, signs, or mints a token,
# including reads in name only (getAccessToken, getOpenIdToken, access,
# getSerialPortOutput, getKeyString, getCredentials). refused_prefixes refuse
# get and list permissions that return data rather than configuration: objects
# (state, run inputs), Firestore documents (the platform's records), Cloud Run
# executions and tasks (other runs' overrides), log entries (the audit copy and
# runner output), Kubernetes secrets, and API keys and user records some
# services return from get.

locals {
  rules = jsondecode(file("${path.module}/rules.json"))

  azure_list_actions = [for a in local.rules.azure.list_actions : lower(a)]
  gcp_verb_pattern   = "\\.(${join("|", local.rules.gcp.verbs)})$"

  refused = {
    azure = [for a in var.actions : a if !(
      can(regex(local.rules.azure.read_pattern, a)) || contains(local.azure_list_actions, lower(a))
    )]
    gcp = [for a in var.actions : a if !(
      can(regex(local.rules.gcp.format, a)) && can(regex(local.gcp_verb_pattern, a)) &&
      !anytrue([for p in local.rules.gcp.refused_prefixes : startswith(a, p)])
    )]
  }
}

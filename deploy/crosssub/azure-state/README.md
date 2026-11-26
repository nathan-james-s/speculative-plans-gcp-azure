# deploy/crosssub/azure-state

Read access for an Azure-hosted platform's plan identities to Terraform state kept in
**another subscription of the same tenant**. The owner of the subscription that holds the
state applies it there. It needs no right in the platform's subscription, and the
platform's deployer needs none in this one.

It creates, in this subscription and nowhere else, one role assignment per state location:
**Storage Blob Data Reader** on the location's container, for its workspace's plan identity
(a managed identity the platform root created). A location with a prefix gets the same ABAC
condition the platform root uses for state in its own subscription (both come from
[modules/azure-state-read](../../../modules/azure-state-read)): blob reads under the prefix,
and list requests whose prefix is under it. The role has no write, no delete, and no lease,
so a plan identity can't write state or take a lock. Nothing else is created: no identity,
no resource group, no role definition, nothing at management-group or tenant scope.

## Use

1. In `deploy/azure`, give each state location in another subscription its
   `subscription_id`, and apply:

   ```hcl
   workspaces = {
     payments = {
       state_locations = [
         { backend = "azurerm", account = "stpaymentsstate", container = "tfstate",
           prefix = "payments/", subscription_id = "<state subscription id>" },
       ]
       developers = ["entra:<object id>"]
     }
   }
   ```

   The platform root grants nothing for that location. Its `crosssub_inputs` output lists,
   per state subscription, what this root needs.

2. Here, as an owner of the state subscription (Owner or User Access Administrator):

   ```bash
   terraform -chdir=../../azure output -json workspace_identities > identities.json
   terraform -chdir=../../azure output -json crosssub_inputs > crosssub.json
   jq --slurpfile ids identities.json --arg sub "<state subscription id>" \
     '.[$sub] | { subscription_id, tenant_id, platform_subscription_id, state_locations,
                  workspace_identities: $ids[0] }' crosssub.json > inputs.auto.tfvars.json
   terraform init && terraform apply
   ```

   Or write the variables by hand: `state_locations` is yours to decide, per workspace. A
   location registered in the platform root but not granted here can't be planned; one
   granted here but not registered there is never used.

3. Apply again here whenever a workspace's locations in this subscription change, or the
   platform root recreates a workspace's identity.

## Variables

| Variable | Notes |
|---|---|
| `subscription_id` | This subscription, which holds the state accounts. The provider works in it, and the root refuses a provider signed in to another. |
| `tenant_id` | The platform's tenant. The root refuses a provider signed in to another tenant: a managed identity can't hold a role in another tenant's subscription. |
| `platform_subscription_id` | The platform's subscription; applying this root there is refused (the platform root grants that state itself). |
| `workspace_identities` | `deploy/azure`'s output, unchanged; only each workspace's `principal_id` is read. |
| `state_locations` | Map of workspace to `[{ account, container, prefix }]` in this subscription. A prefix is empty (the whole container) or ends in `/`, with no leading `/`, `..`, quotes, or backslashes. Locations may not overlap, within a workspace or across workspaces; a workspace not in `workspace_identities` is refused; each account must exist in this subscription. |
| `rbac_propagation_seconds` | Default 60: the wait after the grants, before the apply ends. |

## Outputs

| Output | Notes |
|---|---|
| `state_access` | Per workspace: scope, role, and condition of each grant, for review. It matches `deploy/azure`'s `workspace_identities.<workspace>.external_state`. |

## Tests and status

`tests/root.tftest.hcl` checks offline, with mocked providers, the grants (one per location,
to its own workspace only, on its container, read-only, with the platform root's condition
word for word) and each refusal. **It has not been applied to a real deployment**: the
tenant this platform is tested in has a single subscription.

## State

Local state is for trying it out. The state holds role assignment IDs only, no secret; for
real use keep it in a storage account you control (see `deploy/azure/versions.tf`).

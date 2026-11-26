# Spike: Entra Agent ID blueprints and agent identities from Terraform

This page is a dated record of an experiment run while the platform was being designed, kept
as the evidence behind a design decision. It is for readers who want to check that evidence;
you do not need it to deploy or operate the platform. It describes the code, names, and
defaults of its date, which may have changed since: current behaviour is in
[decisions.md](../decisions.md) and the deployment guides.

Research: [Entra Agent ID is a switch in the Azure root](../../specs/001-speculative-plan-platform/research.md#r13-entra-agent-id-is-a-switch-in-the-azure-root). Run on 2026-11-21 against the test tenant with OpenTofu
1.13.9 and Terraform 1.17.2, `microsoft/msgraph` 0.6.0. The deployer was a service
principal that is Owner of the subscription and holds only the Microsoft Graph application
permission `Application.ReadWrite.OwnedBy`, and no directory role.

**Result in one line**: there is no Terraform resource for Agent ID objects; the `msgraph`
provider can make the documented Graph calls with both tools, but the deployer was refused
every Agent ID call, so **no blueprint or agent identity has been created live**. The module
(`modules/azure-agent-id`) is built from the documentation below and tested offline.

## What Microsoft documents (read 2026-11-21)

Every page below is Microsoft Learn; the date is the page's own `ms.date` and last update.

- **Objects.** An *agent identity blueprint* is a kind of application; a multi-instance
  blueprint needs a *blueprint principal* (a kind of service principal) in the tenant before
  *agent identities* (another kind of service principal) can be created from it. Creating
  the blueprint through Graph does not create its principal.
  ([Fundamental concepts](https://learn.microsoft.com/en-us/entra/agent-id/key-concepts),
  2026-11-06, updated 2026-11-17;
  [Create an agent identity blueprint](https://learn.microsoft.com/en-us/entra/agent-id/create-blueprint),
  2026-11-06, updated 2026-11-17.)
- **Graph v1.0 calls**, from the API reference (each page 2026-02-26, updated between
  2026-03 and 2026-06):

  | Call | Request | Least-privileged application permission | Higher |
  |---|---|---|---|
  | [Create blueprint](https://learn.microsoft.com/en-us/graph/api/agentidentityblueprint-post?view=graph-rest-1.0) | `POST /applications/microsoft.graph.agentIdentityBlueprint` (`displayName` and `sponsors` required) | `AgentIdentityBlueprint.Create` | `AgentIdentityBlueprint.ReadWrite.All` |
  | [Get blueprint](https://learn.microsoft.com/en-us/graph/api/agentidentityblueprint-get?view=graph-rest-1.0) | `GET /applications/{id}/microsoft.graph.agentIdentityBlueprint` | `AgentIdentityBlueprint.Read.All` | `Application.Read.All` |
  | [Delete blueprint](https://learn.microsoft.com/en-us/graph/api/agentidentityblueprint-delete?view=graph-rest-1.0) | `DELETE /applications/{id}/microsoft.graph.agentIdentityBlueprint` | `AgentIdentityBlueprint.DeleteRestore.All` | `AgentIdentityBlueprint.ReadWrite.All` |
  | [Create blueprint principal](https://learn.microsoft.com/en-us/graph/api/agentidentityblueprintprincipal-post?view=graph-rest-1.0) | `POST /servicePrincipals/microsoft.graph.agentIdentityBlueprintPrincipal` (`appId`) | `AgentIdentityBlueprintPrincipal.Create` | `AgentIdentityBlueprintPrincipal.ReadWrite.All` |
  | [Get](https://learn.microsoft.com/en-us/graph/api/agentidentityblueprintprincipal-get?view=graph-rest-1.0) / [delete](https://learn.microsoft.com/en-us/graph/api/agentidentityblueprintprincipal-delete?view=graph-rest-1.0) blueprint principal | `.../servicePrincipals/{id}/microsoft.graph.agentIdentityBlueprintPrincipal` | `...Principal.Read.All` / `...Principal.DeleteRestore.All` | `Application.Read.All` / `...Principal.ReadWrite.All` |
  | [Create agent identity](https://learn.microsoft.com/en-us/graph/api/agentidentity-post?view=graph-rest-1.0) | `POST /servicePrincipals/microsoft.graph.agentIdentity` (`displayName`, `agentIdentityBlueprintId` = the blueprint's **appId**, and a sponsor) | `AgentIdentity.Create.All` | `AgentIdentity.CreateAsManager`, `AgentIdentity.ReadWrite.All` |
  | [Get agent identity](https://learn.microsoft.com/en-us/graph/api/agentidentity-get?view=graph-rest-1.0) | `GET /servicePrincipals/{id}/microsoft.graph.agentIdentity` | `AgentIdentity.Read.All` | `Application.Read.All` |
  | [Delete agent identity](https://learn.microsoft.com/en-us/graph/api/agentidentity-delete?view=graph-rest-1.0) | `DELETE /servicePrincipals/{id}/microsoft.graph.agentIdentity` | `AgentIdentity.DeleteRestore.All` | none |

  The creator of a blueprint or blueprint principal becomes its owner. Deleted objects stay
  restorable for 30 days. Deleting a blueprint deletes its agent identities.
- **Roles for a user.** Creating a blueprint and its principal needs the Agent ID Developer
  or Agent ID Administrator role, unless the tenant setting *Users can create agent
  blueprints* is on; owners of a blueprint can create its agent identities without a role.
  Granting Graph application permissions needs Privileged Role Administrator.
- **Sponsors.** Required on the blueprint and on each agent identity. Users, Microsoft 365
  groups, and groups with dynamic membership; not service principals, agent users, security
  groups, or role-assignable groups; at most five groups and 100 sponsors per identity.
  Graph binds them with `sponsors@odata.bind` on create and through the `sponsors/$ref`
  collection afterwards
  ([Add agentIdentity sponsors](https://learn.microsoft.com/en-us/graph/api/agentidentity-post-sponsors?view=graph-rest-1.0),
  2026-02-26).
- **Credentials.** Agent identities have none; the runtime authenticates as the blueprint
  (a federated credential from a managed identity is the recommended one) and then as the
  agent identity.
- **Licences.** "Agent ID is available for all Microsoft Entra customers." Conditional
  Access, ID Protection, and lifecycle and access-package governance for agents need
  Microsoft Agent 365
  ([Microsoft Entra licensing](https://learn.microsoft.com/en-us/entra/fundamentals/licensing),
  2026-10-07, updated 2026-11-17). Creating blueprints and identities needs no licence.
- **Tokens.** An agent identity acting on its own gets an app-only token with
  `idtyp = app`, `azp`/`appid` = the agent identity's application ID, `oid` = its object ID,
  and the facet claims `xms_act_fct` and `xms_sub_fct` both containing `11`
  (AgentIdentity); `xms_par_app_azp` names the blueprint. Microsoft calls the facet claims
  optional claims. An agent acting for a user gets `idtyp = user` with the user's `oid`; an
  agent's user account gets `xms_sub_fct` `13`
  ([Token claims reference for agent IDs](https://learn.microsoft.com/en-us/entra/agent-id/agent-token-claims),
  2026-11-06, updated 2026-11-19). This is what `internal/auth/entra.go` accepts and
  refuses. A community write-up reports that an agent identity's appId equals its object
  ID; the module reads `appId` and falls back to the object ID.

## What the providers offer (2026-11-21)

- `hashicorp/azuread` 3.10.0 (latest, 2026-09-24): no Agent ID resource or data source, and
  no open issue or pull request for one.
- `azure/azapi` 2.14.0: Azure Resource Manager only; it can't call Microsoft Graph.
- `microsoft/msgraph` 0.6.0: generic `msgraph_resource` (POST to `url`, then GET, PATCH,
  and DELETE at `<url>/<id>`). It sends no `OData-Version` header and has no setting for
  extra headers, so the module uses the type-cast URLs the Graph reference documents rather
  than `POST /applications` with an `@odata.type` body (which the Entra how-to pairs with
  `OData-Version: 4.0`).

## 1. Agent ID calls as the deployer

**Ran**: a root with `msgraph_resource` for the blueprint (sponsor: a random GUID), with
`tofu apply` and `terraform apply`; then the other calls with `az rest` and IDs that don't
exist, so nothing could be created.

| Call | Both tools / `az rest` |
|---|---|
| `POST /v1.0/applications/microsoft.graph.agentIdentityBlueprint` | `403 Authorization_RequestDenied`, "Insufficient privileges to complete the operation." |
| `POST /v1.0/servicePrincipals/microsoft.graph.agentIdentityBlueprintPrincipal` | same |
| `POST /v1.0/servicePrincipals/microsoft.graph.agentIdentity` | same |
| `GET /v1.0/applications/microsoft.graph.agentIdentityBlueprint` | same |
| `GET /v1.0/servicePrincipals/microsoft.graph.agentIdentity` | same |

The refusal came before the sponsor was checked. `Application.ReadWrite.OwnedBy` gives no
Agent ID access, not even to list. No permission or role was granted to get past it.

## 2. Type-cast URLs through the msgraph provider

**Ran**: the same provider with `url = "applications/microsoft.graph.application"` and
`url = "servicePrincipals/microsoft.graph.servicePrincipal"` (types the deployer may
create), with both tools: apply, a second plan, destroy.

**Result**: both tools created the application and its service principal, the second plan
read both back at `<url>/<id>` (a key after the cast segment) and showed no changes, and
destroy deleted both at the same URL. Graph then returned `404` for both.

**Decision**: the module uses `msgraph_resource` with the documented create URLs. Graph's
read and delete paths for the agent types put the cast after the key
(`/servicePrincipals/{id}/microsoft.graph.agentIdentity`); the provider puts it before
(`/servicePrincipals/microsoft.graph.agentIdentity/{id}`), which OData allows and which
worked for the two ordinary types. That it works for the agent types is not proven: if Graph
refused it, the apply would fail right after creating the object, and the object would have
to be deleted by its ID.

## 3. The preflight, live

`deploy/azure/preflight` with `agent_id = true`, planned as the deployer with both tools:
refused at plan time, before anything is created, naming the nine permissions the
deployer lacks. With `agent_id = false` it passes.

## Decisions taken from the documentation

- **A blueprint per workspace.** The runtime authenticates as the blueprint and then as any
  of its agent identities, so one blueprint for the deployment would let one workspace's
  agent runtime act as another workspace's agent. Each workspace gets its own blueprint,
  principal, and agent identity, all with the workspace's sponsor.
- **No credential.** The deployment adds none to a blueprint; the adopter adds one for the
  agent's runtime (a federated credential from a managed identity, preferably). The
  deployment's state then holds no secret.
- **Nothing updated in place.** Sponsors are taken at creation (`sponsors@odata.bind`) and
  Graph documents no update of the binding, so a change to a workspace's sponsor or name
  replaces its three objects.
- **Sponsors as directory objects.** `directoryObjects/<id>` (the form Graph's sponsor
  reference uses) binds a user or a group alike, so `agent_sponsors` takes
  `entra:<object id>` for either.
- **The principal.** `entra:agent:<appId of the agent identity>`, lower-case, a cloud agent
  with plan and drift in its own workspace; the API's caller role is assigned to the agent
  identity's object ID.

## What was not proven

- Creating a blueprint, blueprint principal, or agent identity; its sponsor binding through
  `directoryObjects/<id>` (the form Graph's sponsor reference uses); reading or deleting one
  through the provider.
- Assigning the Plan API's `caller` app role to an agent identity with
  `Application.ReadWrite.OwnedBy` (proven for managed identities in
  [azure-identity-ingress.md](azure-identity-ingress.md)).
- An agent identity's token reaching the Plan API: the claim handling in
  `internal/auth/entra.go` is tested with constructed tokens only.
- A user deployer: the `msgraph` provider then uses the Azure CLI's token, whose delegated
  permissions for the Agent ID APIs were not checked.

To prove them, an adopter or maintainer with a tenant where the deployer holds the
permissions in [deploy-azure.md](../deploy-azure.md#the-agent-id-switch) applies
`deploy/azure` with `enable_agent_id = true` with each tool, checks the objects with Graph,
requests an agent identity token for the API, and destroys.

**Since then (2026-11-23).** With the nine permissions granted, an apply with OpenTofu
created the objects, bound a Microsoft 365 group as sponsor through `directoryObjects/<id>`,
read them back through the provider, and assigned each agent identity the API's `caller` role
with `Application.ReadWrite.OwnedBy`. Two defects of the module showed and were fixed: its
lookup of the API's service principal, in the apply that creates it, found nothing; and Graph
returns tags in another order, which replaced every agent identity on the next apply
([validation-azure.md](../validation-azure.md#run-of-2026-11-23)). Graph sets a blueprint's
`appId` equal to its object ID. Still not proven: an agent identity's token reaching the Plan
API, because the deployer, the blueprints' owner, was refused adding a federated credential to
a blueprint without `AgentIdentityBlueprint.AddRemoveCreds.All`; a user deployer; Terraform
rather than OpenTofu; and a destroy.

## Cleanup

Nothing Agent ID related was created. The spike's application and service principal
(`<prefix>-*`) were destroyed by both tools, confirmed absent, and removed from
deleted items by their object IDs; a final listing of live and deleted applications and
service principals by that prefix was empty. State was kept outside the repository and
deleted.

Found along the way: after its own application is purged, the deployer
(`Application.ReadWrite.OwnedBy`) gets `403`, not `404`, when it reads that object ID in
deleted items, since it can no longer show ownership.

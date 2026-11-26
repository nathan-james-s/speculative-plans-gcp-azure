# modules/azure-agent-id

Microsoft Entra Agent ID for cloud agents on the Azure host: `deploy/azure` uses it when
`enable_agent_id = true`. For each workspace it creates, through Microsoft Graph (the
`msgraph` provider), three objects, all sponsored by the workspace's sponsor:

| Object | Graph request | Notes |
|---|---|---|
| An agent identity blueprint, `<name>-<workspace>-blueprint` | `POST /applications/microsoft.graph.agentIdentityBlueprint` | The deployer becomes its owner. No credential. |
| Its blueprint principal | `POST /servicePrincipals/microsoft.graph.agentIdentityBlueprintPrincipal` | Needed before agent identities can be created from a multi-instance blueprint. |
| One agent identity, `<name>-<workspace>` | `POST /servicePrincipals/microsoft.graph.agentIdentity` | Created from that blueprint. |

A blueprint per workspace, because whoever holds a blueprint's credential can get tokens
for every agent identity of that blueprint: with one shared blueprint, one workspace's agent
runtime could act as another workspace's agent. Blueprints cost nothing.

For each agent identity:

| Access | Grant |
|---|---|
| Token for the Plan API | The API application's `caller` app role (the API requires assignment). |
| Platform assignment | One record: `entra:agent:<client id>`, `cloud_agent`, its own workspace only, `plan` and `drift`. |
| Anything in Azure | **None.** No Azure role, no state access, no secret. |

The Plan API maps an agent identity's app-only token to `entra:agent:<azp>` as a cloud agent
(`internal/auth/entra.go`) and refuses every other agent token shape, in particular an
agent acting for a signed-in user.

## Inputs

| Variable | Notes |
|---|---|
| `name` | The deployment's name prefix. |
| `workspaces` | Every workspace; each gets exactly one agent identity. |
| `sponsors` | Workspace → `entra:<object id>` of a user, a Microsoft 365 group, or a group with dynamic membership. Every workspace needs one; a sponsor for an unknown workspace is refused. Graph refuses service principals, agent identities, security groups, and role-assignable groups as sponsors. |
| `api` | `{ object_id, caller_role_id }`: the Plan API's service principal and its caller app role, from `modules/azure-platform`'s `api_principal` output. The module makes no directory lookup: one made in the same apply that creates the principal found nothing on a real tenant. |
| `records` | `{ table_id, ready }` of the platform's record table. |
| `tags` | Written as `key=value` tags on the blueprints and identities. |

Outputs: `identities` (per workspace: the agent identity's object ID, client ID, principal,
and sponsor, and its blueprint's object ID, client ID, and principal object ID),
`assignments`.

## Tags

The blueprints, their principals, and the agent identities carry `tags` as `key=value`
strings (`tests/agent_id.tftest.hcl`). These can't carry tags: app role assignments and the
registry's table entities.

## What it does not do

- **No credential.** The agent runtime authenticates as its workspace's blueprint, so each
  blueprint needs a credential before its agent can get a token. Add one yourself,
  preferably a federated identity credential for the runtime's managed identity or
  workload identity
  (`POST /applications/<blueprint object id>/federatedIdentityCredentials`; it needs
  `AgentIdentityBlueprint.AddRemoveCreds.All`: on a real tenant, owning the blueprint was not
  enough for a service principal). The module creates none, so the deployment's state holds
  no secret.
- **No updates in place.** Graph takes sponsors when an object is created; it documents no
  update of that binding. A change to a workspace's sponsor, or to `name`, replaces that
  workspace's blueprint, principal, and agent identity: the agent gets a new client ID, and
  the new blueprint needs the runtime's credential again.
- **No governance features.** Conditional Access, ID Protection, and lifecycle policies for
  agents need Microsoft Agent 365 licences; nothing here depends on them.

## Rights

A service principal deployer needs these Microsoft Graph application permissions, with
admin consent (granting them takes a Privileged Role Administrator), on top of
`Application.ReadWrite.OwnedBy`:

`AgentIdentityBlueprint.Create`, `AgentIdentityBlueprint.Read.All`,
`AgentIdentityBlueprint.DeleteRestore.All`, `AgentIdentityBlueprintPrincipal.Create`,
`AgentIdentityBlueprintPrincipal.Read.All`, `AgentIdentityBlueprintPrincipal.DeleteRestore.All`,
`AgentIdentity.Create.All`, `AgentIdentity.Read.All`, `AgentIdentity.DeleteRestore.All`.

The `...ReadWrite.All` permissions of the three families cover all but
`AgentIdentity.DeleteRestore.All`. The root's preflight checks these at plan time.

## Status

Offline tests (`tests/agent_id.tftest.hcl`, mocked providers) prove the requests, the
sponsor checks, and the assignment records. On a real tenant, with the permissions above
granted, the module created a blueprint, its principal, and an agent identity for each of
three workspaces (2026-11-23), and an agent identity then called a deployment with its own
token (2026-11-24); see
[docs/validation-azure.md](../../docs/validation-azure.md#entra-agent-id-end-to-end). Before
the permissions were granted, every call was refused with `403 Authorization_RequestDenied`,
and the `msgraph` provider's handling of type-cast URLs (create, read, delete at
`<collection>/microsoft.graph.<type>/<id>`) was proven live with ordinary applications and
service principals. See [docs/spikes/agent-id.md](../../docs/spikes/agent-id.md).

**Destroy.** The provider deletes each object at its own URL
(`DELETE /servicePrincipals/microsoft.graph.agentIdentity/<id>`, and the same for blueprint
principals and blueprints) and then reads it until Graph answers 404. On a real tenant
(2026-11-24) each delete answered 200 or 204 and read back as 404 within about 10 s, so the
three objects of a workspace go in about 35 s. Two earlier versions failed here:

- With a `retry` on "does not exist" or "not found" on the agent identity and blueprint
  principal, the provider retried the 404 of the wait itself until its 30-minute timeout, so
  `destroy` failed and never reached the blueprints (2026-11-23 and 2026-11-24). The module
  sets no such retry; creating the three objects back to back needs none (each was accepted at
  the first request).
- A destroy-time request at Graph's documented blueprint URL
  (`DELETE /applications/<id>/microsoft.graph.agentIdentityBlueprint`), sent before the
  provider's own delete, made that delete get 404, which the provider reports as an error. The
  module no longer sends it, and a `removed` block drops it from an existing deployment's
  state without running it.

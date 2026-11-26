# Spike: app-role assignment with OwnedBy, and Container Apps ingress IP restrictions

This page is a dated record of an experiment run while the platform was being designed, kept
as the evidence behind a design decision. It is for readers who want to check that evidence;
you do not need it to deploy or operate the platform. It describes the code, names, and
defaults of its date, which may have changed since: current behaviour is in
[decisions.md](../decisions.md) and the deployment guides.

Research: [identity hardening](../../specs/001-speculative-plan-platform/research.md#r31-identity-hardening) and [exposure, cost, and operations](../../specs/001-speculative-plan-platform/research.md#r33-exposure-cost-and-operations). Run on 2026-11-17 in a fresh
subscription, region `eastus`, with OpenTofu 1.13.9, `azurerm` 5.14.0, and `azuread` 3.10.0.
The deployer was a service principal that is Owner of the subscription and holds only the
Microsoft Graph application permission `Application.ReadWrite.OwnedBy`.

## 1. Assigning an app role on an owned application

**Ran**: one Terraform root that created:

- an application with an `Application`-type app role (`runner`), owned by the deployer;
- its service principal, owned by the deployer, with `app_role_assignment_required = true`;
- a user-assigned managed identity;
- `azuread_app_role_assignment` of the `runner` role to the managed identity, with the
  application's service principal as the resource.

**Result**: the apply succeeded. Microsoft Graph then showed the assignment
(`GET /servicePrincipals/{id}/appRoleAssignedTo` returned the managed identity with
`principalType = ServicePrincipal` and the role's ID), and `appRoleAssignmentRequired` was
`true`. Destroy removed the assignment, service principal, and application cleanly.

**Decision**: `Application.ReadWrite.OwnedBy` is enough for the deploy to require assignment
on its own applications and to assign app roles on them, for both managed identities and
users. The identity hardening decision holds. `modules/azure-platform` uses this for the API application: assignment
required, with every developer, admin, and service caller assigned a `caller` role. The
cross-cloud audience application, built since in `deploy/crosscloud/azure-host-gcp-state`,
restricts tokens to runner identities the same way: assignment required, with a `runner` role
assigned to each workspace's managed identity.

## 2. Container Apps ingress IP restrictions

**Ran**: a Container Apps environment on the Consumption profile only, with no custom
network, and an external container app with one `ip_security_restriction` (`Allow`).

| Allowed range | Request from the allowed address | Result |
|---|---|---|
| this machine's `/32` | `GET /` | 200 (3 of 3) |
| `203.0.113.0/24` (documentation range) | `GET /` | 403 `RBAC: access denied` (2 of 2) |

The environment reported one workload profile, `Consumption`, and no `vnetConfiguration`.

**Cost**: the Azure retail prices API for Container Apps in East US lists these meters only:
vCPU and memory (active and idle), requests, dedicated plan vCPU, memory, and management, GPU,
dynamic sessions, and three 0.10 USD/hour "Environment" meters (management, planned
maintenance, private endpoint). There is no meter for IP restrictions. The billing
documentation says the management charge applies to dedicated workload profiles, private
endpoints, and planned maintenance, none of which a Consumption-only environment uses.

**Decision**: `api_allowed_cidrs` uses ingress IP restrictions at no extra cost on the minimal
profile. When the list is empty the API stays open and authenticates every request, as research.md planned.
The platform module must not turn on planned maintenance or private endpoints on the minimal
profile, because each adds about 73 USD a month.

## Found along the way

- **One Container Apps environment per subscription.** The second environment failed with
  `MaxNumberOfRegionalEnvironmentsInSubExceeded` in the same region, and a third, in another
  region, with `MaxNumberOfGlobalEnvironmentsInSubExceeded`: this subscription may hold one
  environment in total. The platform needs exactly one, but it can't share a subscription
  that already has one without a quota increase. `deploy/azure/preflight.tf` warns when an
  environment already exists.
- **Deleting an environment takes a long time.** The spike environment stayed
  `ScheduledForDelete`; destroying it took 24 minutes 10 seconds.
- `azurerm` 5.x renamed `azurerm_storage_queue.resource_manager_id`: `id` is now the
  resource-manager ID.

## Cleanup

Both roots destroyed; the resource groups, application, and service principal are gone.

# Speculative Plans Platform Constitution

A self-hosted, open-source platform that lets developers and AI agents run real, read-only
OpenTofu/Terragrunt speculative plans of uncommitted code, deployable to a new Azure
subscription or GCP project with a single `terraform apply`.

## Core Principles

### I. Read-Only by Construction (NON-NEGOTIABLE)

- Plan identities MUST NOT be able to apply, write resources, write state, or take a state lock.
  This MUST hold through the roles granted, not through flags: no blob lease in Azure, no
  `storage.objects.create` on state in GCP.
- Every operation MUST also run with `-lock=false -input=false`.
- The platform MUST NOT create, hold, or accept any credential that can apply. Apply belongs to
  the adopter's CI/CD, which this platform never touches.

Rationale: a guarantee enforced by IAM survives a bug or a bypassed flag; one enforced by
convention doesn't.

### II. Callers Never See State or Secrets (NON-NEGOTIABLE)

- Callers (developers, local agents, cloud agents, service callers) MUST NOT hold any role on
  state storage, secret stores, or the platform's queues and blobs.
- The plan binary and raw plan JSON MUST NOT be persisted or returned.
- All returned output (plan text, structured summary, generated HCL) MUST pass redaction:
  secret scanning plus exact-value scrubbing of every secret the runner loaded, including
  common encodings.
- Results MUST be visible only to the requester and platform admins.

Rationale: any credential that can plan can read cleartext secrets in state, so the credential
stays on the platform and only redacted output leaves it.

### III. Submitted Code Is Untrusted

- The static source check MUST run before any Terragrunt or OpenTofu command touches the
  bundle, including `render`, which executes code. It MUST use allowlists and fail closed.
- Untrusted configuration MUST be evaluated only inside the runner of the workspace it will be
  planned in, after the source check passes. That runner MUST verify the real state location
  against its own workspace's registered locations before planning. A workspace named by a
  caller is a claim, never a trusted input.
- Runners MUST install providers only from a platform-controlled mirror and modules only from
  allowlisted sources. Nothing in a bundle may influence credentials, credential mapping, or
  endpoints.
- Runners MUST have egress only to an explicit allowlist on every host and profile, with four
  documented exceptions. Two are on the `minimal` profile. On Azure, runner egress is not
  restricted, because any egress control carries a fixed monthly cost. On GCP, the allowlist
  is every Google API (`*.googleapis.com`) and no other host: only Google providers are
  supported, and data could reach a Google API in another project, because closing that needs
  VPC Service Controls (organization level) or a paid proxy above the idle-cost limit. Two
  are on the `hardened` profile, where every other destination goes through an allowlisting
  proxy. On Azure, runners reach Azure Storage and Key Vault through service endpoints, so
  they can reach any storage account or vault in the region, not only the platform's;
  closing that needs private endpoints, whose fixed charge takes the profile above the
  idle-cost limit. On GCP, runners still reach every Google API on the private path, and
  Secret Manager and Firestore have no network control; closing that needs VPC Service
  Controls (organization level). In every case what the runner can do at such a destination
  is still limited to what its read-only identity is granted. All four exceptions MUST be
  stated prominently in the deployment documentation and in the conformance report.
- Agents are treated as untrusted code authors, the same as humans. Plan output is data;
  nothing in it is ever treated as an instruction.

### IV. One Workspace, One Identity

- A workspace is a set of state locations plus exactly one read-only identity, one runner job,
  and one dispatch path (a queue where the host uses one); when switched on for the
  workspace, also one warm runner with the same identity, and an offer channel only that
  identity reads. No plan identity may read more than one workspace's state, in either cloud.
- A runner identity MUST have no access to the platform's shared records and MUST be confined
  to its own workspace's run inputs and output. At run time only the API reads and
  writes shared records; the deployment itself writes workspace and assignment records.
- Cross-cloud access MUST use workload identity federation with short-lived tokens. No stored
  cloud keys, anywhere, in either direction. No platform identity may have a key or client
  secret. On a GCP project without an organization, Cloud Storage accepts HMAC-signed requests
  from any holder of an HMAC key: the platform creates no HMAC key, the permission check MUST
  fail if any platform identity has one, and refusing HMAC requests (the organization policy
  `storage.restrictAuthTypes`) is a documented adopter step.
- The Plan API MUST authorize every request for the workspace and the operation by caller type.
  A gateway may authenticate and rate-limit but never decides what a caller may plan.
- The Plan API MUST audit every request that starts a run, changes something, or is refused
  for a signed-in caller, every finished run, and each caller's first fetch of a run's result.
  Status polls, `whoami`, and unit listings are not audited. Refusals of unauthenticated
  callers may be stored up to a fixed rate and counted in aggregate beyond it, with every one
  in the host's logging service.
- Any accepted exception to isolation (for example shared third-party read-only credentials)
  MUST be documented with its limits.

### V. Two Hosts, One Core

- The platform MUST be deployable hosted in Azure or hosted in GCP. Either host MUST be able to
  plan units whose state is in Azure or in GCP.
- The Plan API, runner, CLI, MCP server, and policies are one cloud-neutral codebase. Cloud
  services (queue, blob, secrets, identity, job launch) sit behind narrow interfaces with an
  Azure and a GCP implementation.
- A capability is not done until it works on both hosts, or the gap is recorded in the spec
  with a reason.

### VI. One Apply From a Fresh Account

- A person with a new Azure subscription or GCP project MUST be able to deploy with
  `terraform init` and `terraform apply` (or the `tofu` equivalents) and a small variables file.
  No manual portal steps, no pre-existing gateway, firewall, or registry.
- Deployment MUST need no more than subscription-level rights in Azure (plus the directory
  rights to register applications) or project-level rights in GCP. No management-group,
  tenant-root, organization, or folder-level resources or roles.
- A capability that needs higher rights or a manual step (for example Entra Agent ID, or an
  audience-bound sign-in client on GCP) MUST be an opt-in switch that is off by default, so the
  default deploy still meets the two rules above.
- Controls that need rights above the subscription or project (organization policies, VPC
  Service Controls, billing-account budgets, restricting which identities Google issues ID
  tokens to) are not part of the default deploy. Each MUST be documented as an adopter step or
  an accepted exception. On GCP the API's audience and assignment checks stand in for
  restricting token issuance, and the API's request logs are kept out of the
  default log bucket and audit lines go to a bucket of their own, instead of a budget and an
  ingestion cap.
- Infrastructure code MUST work with both Terraform and OpenTofu.
- The default profile is `minimal` (low cost, fast to deploy); `hardened` (a private network
  whose only route to the internet is a proxy that allows exact allowlisted names, and
  platform stores closed to other networks) is opt-in. Every security difference between the two MUST be
  documented, and Principles I–IV MUST hold in both.

### VII. Guarantees Are Tests

- Every guarantee in Principles I–IV MUST have an automated conformance test that tries to
  break it against a real deployment: take a lock, write state, read state as a caller, leak a
  planted secret, cross a workspace boundary, escape the egress allowlist.
- Design assumptions about third-party behaviour (backend locking, credential-free render,
  federation token sources) MUST be proven by a test before features build on them.
- The repo MUST ship a sample estate, with a planted secret in state, that the conformance
  suite runs against in both clouds.

### VIII. Small Custom Surface, Copyable by Design

- Prefer managed services and open-source tools (OpenTofu, Terragrunt, conftest, gitleaks) over
  custom code. Custom code is limited to the Plan API, the runner entrypoint, the CLI/MCP
  server, and policy content. No paid IaC SaaS dependency.
- The repo is a reference others copy: no organization-specific names, tenants, or assumptions;
  every module documented; tool versions pinned in one place; released images signed.

## Scope and Technology Constraints

- **Language**: Go for the Plan API, runner entrypoint, and the `iac` CLI (which also serves as
  the local MCP server). Rego for source, location, and plan policy.
- **Planned engine**: OpenTofu with Terragrunt by default.
- **Callers in scope**: developers, local AI agents, cloud AI agents, and service callers.
- **Operations in scope**: plan, drift check (refresh-only and full), and import/generate.
  Cloud agents and service callers do not get import/generate.
- **Interfaces in scope**: REST with SSE streaming, the CLI, the local MCP server, and remote
  MCP tools.
- **Cloud agent identity**: GitHub OIDC federation and Microsoft Entra Agent ID are both in
  scope.
- **Out of scope**: applying changes, changing an adopter's CI/CD, and owning or migrating
  state.
- **License**: Apache-2.0.

## Development Workflow and Quality Gates

- Work is spec-driven: each workstream has a spec, plan, and tasks before implementation.
- Contracts (the REST API, the runner contract, the cloud interfaces) are agreed before
  parallel workstreams start, and change only through the spec.
- Every change passes formatting, linting, unit tests, and policy tests in CI. Changes to
  identities, roles, policies, egress, or redaction also need the affected conformance tests.
- Plans and reviews MUST check the change against this constitution. A deviation needs a
  written justification in the plan's complexity tracking, and Principles I and II have no
  exceptions.
- No secrets, account identifiers, or tenant-specific values are committed.

## Governance

This constitution supersedes other practices in the repo. Amendments are made by pull request
that states the reason, updates the version, and updates any spec or template the change
affects. Versioning is semantic: MAJOR for removing or redefining a principle, MINOR for adding
or materially expanding one, PATCH for clarifications. Compliance is reviewed in every plan and
every pull request.

**Version**: 1.4.0 | **Ratified**: 2026-11-17 | **Last Amended**: 2026-11-22

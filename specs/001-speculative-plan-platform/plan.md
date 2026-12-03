# Implementation Plan: Speculative Plan Platform

**Branch**: `001-speculative-plan-platform` | **Date**: 2026-11-17, brought up to the build on
2026-11-22 and to the validation records on 2026-11-25 | **Spec**: [spec.md](spec.md)

**Input**: Feature specification from `/specs/001-speculative-plan-platform/spec.md`

## Summary

Build a self-hosted platform that runs real, read-only OpenTofu/Terragrunt plans of uncommitted
code for developers and AI agents. One cloud-neutral Go codebase (Plan API, runner, `iac`
CLI/MCP server, source checker) runs on either of two hosts: Azure (Container Apps and
event-driven jobs) or GCP (Cloud Run service and jobs). Each workspace has one read-only
identity and one runner job. Guarantees come from IAM (no write, no lock), a fail-closed static
source check, mirror-only providers, and redaction built from plan data, and are proven by a
conformance suite. Each host deploys from one Terraform/OpenTofu root into an empty
subscription or project. Decisions and evidence are in [research.md](research.md).

## Technical Context

**Language/Version**: Go 1.27 (services, CLI, checker); HCL for infrastructure, valid for both
Terraform ≥ 1.13 and OpenTofu ≥ 1.13 (the roots and modules declare `required_version = ">= 1.13"`; docs/decisions.md, "One Terraform and OpenTofu floor"); Rego
for plan policy. CI checks with the Terraform and OpenTofu versions in `versions.env`.

**Primary Dependencies**: `hashicorp/hcl/v2` (source check, location extraction);
`modelcontextprotocol/go-sdk` v1.8.0; Azure and Google Cloud Go SDKs behind the cloud
interfaces; a JWT/JWKS library for token validation. Runner image tools, pinned in
`versions.env`: OpenTofu 1.13.9, Terragrunt 1.2.2, conftest 0.71.1, gitleaks 8.30.1.

**Storage**: Azure host: Table Storage (registry, assignments, runs, audit), Blob Storage
(bundles, output chunks), Storage Queues (dispatch), Key Vault (third-party credentials).
GCP host: Firestore, Cloud Storage, direct job execution (no queue), Secret Manager, and a
Pub/Sub topic per workspace whose warm runner is on (offers of runs to the warm instance).

**Testing**: `go test` for unit and contract tests (cloud interfaces tested against in-memory
fakes and, in integration, real services); a source-check corpus of allowed and denied
fixtures; `tofu test`/`terraform validate` on both tools for infrastructure; conformance and
end-to-end suites in Go against live deployments on both hosts.

**Target Platform**: Linux containers (amd64) on Azure Container Apps and Cloud Run; CLI for
macOS, Linux, and Windows.

**Project Type**: multi-component: two services, a CLI, infrastructure modules, policies,
sample estate, and test suites in one repository.

**Performance Goals** (SC-002, SC-005): on a warm platform, the run reported accepted within
10 s of the command and a single-unit sample plan finished in under 4 minutes; with the
optional warm runner on for a workspace (built and measured on both hosts: GCP on
2026-11-22, Azure on 2026-11-23, and the hardened profile of each on 2026-11-24;
docs/validation.md), the runner's first line within 60 s; 200 concurrent runs across
workspaces.

**Constraints**: idle cost under 50 USD a month on every host and profile, aiming for zero
(opt-in features with a fixed charge, such as the warm runner and the image mirror on Azure,
are listed with their cost in docs/cost.md);
deploy rights limited to one subscription (plus app registration) or one project; no stored
cross-cloud credentials; run time limit 30 minutes by default.

**Scale/Scope**: hundreds of developers plus agents; tens of workspaces per deployment; 59
functional requirements (FR-001 to FR-059) across 10 user stories.

## Constitution Check

*GATE: Must pass before Phase 0 research. Re-check after Phase 1 design.*

| Principle | Status | How the design meets it |
|---|---|---|
| I. Read-only by construction | Pass | Reader-only roles (no blob write, no object create); `-lock=false -input=false`; no-state units planned on an in-run local backend; conformance tests attack both. |
| II. Callers never see state or secrets | Pass | Callers hold only an API token; raw output is never streamed; output is built from plan data and redacted in three layers; plan files stay in the run's temp filesystem. |
| III. Submitted code is untrusted | Pass (v1.1.0) | Source check runs first and fails closed; configuration is evaluated only in the workspace's runner, which enforces the location rule (R5); mirror-only providers; egress allowlist everywhere except the four documented exceptions of Principle III: two on the minimal profiles (Azure: egress not restricted; GCP: every Google API; R20, R23) and two on the hardened profiles (Azure: the Storage and Key Vault service endpoints; GCP: every Google API, and Secret Manager and Firestore without a network control; R19, R23), listed since constitution 1.4.0. |
| IV. One workspace, one identity | Pass (v1.2.0) | One identity, job, and dispatch path per workspace, and when switched on one warm runner with the same identity (constitution 1.4.0); prefix scoping for shared containers; federation only across clouds; API authorizes every request. Runners have no record-store access and read only their own runs' inputs (R28, R29); no platform identity has a key or client secret (R31). Shared third-party credentials are opt-in and documented. |
| V. Two hosts, one core | Pass | Cloud services behind five narrow interfaces, each with an Azure and a GCP implementation and a shared contract test. |
| VI. One apply from a fresh account | Pass | One root per host. Cross-cloud bindings are a second, optional root. Entra Agent ID (`enable_agent_id`) and GCP audience-bound sign-in (`oauth_client_id`) are opt-in switches, off by default, because they need directory roles or one console step (R13, R14). |
| VII. Guarantees are tests | Pass | Conformance suite maps one-to-one to FR-010–FR-020; thirteen spikes (research.md) precede dependent features. |
| VIII. Small custom surface | Pass | No gateway product, no resolve job, no custom queue. Custom code: API, runner, CLI/MCP, checker. |

**Post-design re-check**: passes against constitution 1.4.0. Version 1.3.0 recorded the GCP
minimal-profile exceptions and the audit scope; version 1.4.0 (2026-11-22) added the two
hardened egress exceptions beside the two minimal ones, the optional warm runner under
Principle IV, and what the hardened profile adds. Version 1.1.0 revised
Principle III (runner-side resolution; the Azure minimal egress exception); version 1.2.0
added to Principle IV that runner identities have no access to the shared records and that
no platform identity has a key or client secret, which R28 to R32 implement. Those changes,
the GCP sign-in default, and Agent ID as a switch were decided on 2026-11-17 under the owner's
delegation ([docs/decisions.md](../../docs/decisions.md#how-these-decisions-were-made)).
Later decisions about defaults (sample estate off, the uniform per-instance rate limit,
scheduled GitHub jobs as cloud agents, drift checks on default-branch code, gcloud sign-in as
a switch) are in [docs/decisions.md](../../docs/decisions.md).

## Architecture

```text
caller ──token──▶ Plan API ──dispatch──▶ workspace runner job ──read-only──▶ state + cloud APIs
  │                 │  ▲                        │
  │ bundle upload   │  └── output chunks ◀──────┘ (redacted)
  ▼                 ▼
 iac CLI / MCP    registry, assignments, runs, audit
```

**Request path**

1. The CLI runs the source check and location extraction locally, asks the API which workspace
   owns the state location, bundles the working tree, and uploads only unseen content.
2. The API validates the token against trusted issuers, authorizes principal × workspace ×
   operation × caller type, validates the bundle, applies rate limits and dedupe, writes the
   run and audit records, writes the run's request and its own copy of the bundle under the
   workspace's blob prefix, and dispatches to that workspace's runner.
3. The runner reads its request and bundle, runs the gates and the operation (see
   [contracts/runner.md](contracts/runner.md)), writes redacted output chunks ending with a
   status chunk, and exits. Its filesystem is destroyed. It has no access to the record store
   or to any other workspace's prefix.
4. The API tails output chunks and streams them as events; clients resume by chunk index. It
   applies the status chunk to the run record.

**Cloud interfaces** (see [contracts/cloud-interfaces.md](contracts/cloud-interfaces.md)):
`Dispatcher`, `RecordStore`, `BlobStore`, `SecretStore`, `RunnerIdentity`.

| Concern | Azure host | GCP host |
|---|---|---|
| API | Container App, scale to zero | Cloud Run service, scale to zero |
| Runner | Event-driven Container Apps job per workspace | Cloud Run job per workspace |
| Dispatch | Storage Queue per workspace | Direct job execution with overrides |
| Warm runner (optional) | A Container App replica taking messages from the workspace's queue | A Cloud Run worker pool instance taking offers from a Pub/Sub subscription; the job is still started for every run |
| Records | Table Storage | Firestore |
| Bundles and output | Blob Storage | Cloud Storage |
| Third-party credentials | Key Vault | Secret Manager |
| Workspace identity | User-assigned managed identity | Service account |
| State scope | Blob Data Reader, optional ABAC prefix | Object Viewer on a managed folder per prefix; on the bucket when the prefix is empty |
| Other-cloud access | Workload identity pool trusting Entra | Federated credential trusting Google |
| Developer sign-in | Entra app registration | Google identity token; optional OAuth client |
| Egress, minimal | None (documented exception) | Direct VPC egress: Google APIs on the private path only, by firewall rules |
| Egress, hardened | VNet, NSG, a proxy VM that allowlists by TLS server name | Google APIs on the private path, every other name through a proxy VM (e2-micro) that allowlists by TLS server name (Cloud NGFW FQDN rules were tried and rejected: they allow addresses, not names) |

## Project Structure

### Documentation (this feature)

```text
specs/001-speculative-plan-platform/
├── plan.md
├── research.md
├── data-model.md
├── quickstart.md
├── contracts/
│   ├── plan-api.openapi.yaml
│   ├── runner.md
│   ├── cloud-interfaces.md
│   ├── cli-mcp.md
│   └── deploy-variables.md
├── tasks.md
└── frozen-changes.md   # every change to a frozen file after the freeze
```

### Source Code (repository root)

Everything below exists. The CLI's logic is in `internal/cli/`; `cmd/iac/main.go` only wires
it to the process, so task paths written as `cmd/iac/...` in [tasks.md](tasks.md) are in
`internal/cli/...`. Likewise the deploy test that tasks call `tests/e2e/deploy_test.go` is
two files, `tests/e2e/deploy_azure_test.go` and `tests/e2e/deploy_gcp_test.go`.

```text
cmd/
├── planapi/                 # Plan API service
├── runner/                  # runner entrypoint
└── iac/                     # CLI and local MCP server (main only)
internal/
├── cli/                     # the iac commands, sign-in, bundling, the local MCP server
├── model/                   # domain types and validation
├── config/                  # environment configuration
├── apierr/                  # problem+json errors, logging
├── wire/                    # selects the cloud implementation
├── api/                     # HTTP handlers, SSE, remote MCP tools (gen/ is generated)
├── auth/                    # trusted issuers, token validation, principals
├── authz/                   # assignments, caller types, rate limits, quotas
├── bundle/                  # pack, manifest, validate
├── sourcecheck/             # static allowlist checker (HCL AST)
├── locate/                  # state-location extraction
├── runner/                  # gates, operations, environment lockdown
├── redact/                  # masks, exact-value scrubbing, gitleaks wrapper
├── summary/                 # structured summary and plan text from plan data
├── cloud/
│   ├── iface/               # the five interfaces; contracttest/ holds the shared contract tests
│   ├── hostreg/             # registry the cloud packages register their host in
│   ├── azure/
│   ├── gcp/
│   └── memory/              # in-memory fakes for tests and local runs
├── mcp/                     # tool definitions shared by local and remote
└── testtools/               # finds the external tools tests run (tests only)
deploy/
├── azure/                   # root: Azure host
├── gcp/                     # root: GCP host
├── crosscloud/              # cross-cloud state: one root per direction
│   ├── azure-host-gcp-state/
│   └── gcp-host-azure-state/
└── crosssub/
    └── azure-state/         # Azure state in another subscription, applied by that subscription's owner
modules/
├── azure-platform/  azure-workspace/
├── azure-hardened/  azure-agent-id/
├── azure-state-read/                      # the read-only grant on azurerm state (role and prefix condition), shared by azure-workspace and deploy/crosssub
├── gcp-platform/    gcp-workspace/
├── gcp-hardened/                          # the GCP hardened profile's egress proxy
├── read-actions/                          # the extra read actions allowlist, shared with the permission check
└── sample-estate-azure/  sample-estate-gcp/
images/
├── runner/                  # Dockerfile, provider mirror manifest
├── planapi/
└── go-licenses.sh           # collects the licence texts the images carry
policies/plan/               # starter plan policy (Rego) and tests
examples/
├── sample-estate/           # local/, azure/, gcp/: Terragrunt and plain units; mixed/: state in both clouds
├── mcp/                     # MCP Inspector configuration and check script
├── github-cloud-agent/      # workflow using OIDC
└── drift-scheduler/         # sample service caller
tests/
├── sourcecheck-corpus/      # allowed/ and denied/ fixtures
├── conformance/             # attacks on FR-010–FR-020, FR-049, FR-050; permcheck/ (FR-048) and cmd/permcheck
├── consistency/             # files kept in step: default catalog and mirror, credential names, version pins
├── e2e/                     # local suite (local, drift, generate, credentials, workspace, nonhuman,
│                            # warm, policy archive, local MCP), crosscloud_test.go, and one deploy test
│                            # per host: deploy_azure_test.go, deploy_gcp_test.go
└── warmprobe/               # a probe of how Container Apps restarts a container that exits (run by hand)
docs/                        # guides, decisions, security model, validation records, spikes/
.github/                     # workflows (ci, release, permcheck, base-images), scripts/, dependabot, CODEOWNERS
Makefile                     # build, test, lint, tf-validate, tf-test, images, the suites
versions.env                 # pinned tool versions
```

**Structure Decision**: one Go module at the repository root with three binaries and shared
`internal/` packages; infrastructure split into per-host roots that compose shared modules.
Host-specific code lives only under `internal/cloud/{azure,gcp}` and `modules/`.

## Workstreams

Contracts in `contracts/` are frozen first; after that these can run in parallel sessions.
Each touches its own directories.

| # | Workstream | Directories | Depends on |
|---|---|---|---|
| W0 | Foundations: module, CI, `versions.env`, interfaces, in-memory fakes, contract tests | repo root, `internal/cloud/iface`, `internal/cloud/memory` | — |
| W1 | Source check and location extraction, with corpus | `internal/sourcecheck`, `internal/locate`, `tests/sourcecheck-corpus` | W0 |
| W2 | Runner: gates, operations, lockdown, redaction, summary; runner image | `internal/runner`, `internal/redact`, `internal/summary`, `images/runner` | W0, W1 |
| W3 | Plan API: auth, authz, bundles, dispatch, streaming, audit, remote MCP | `internal/api`, `internal/auth`, `internal/authz`, `internal/bundle`, `cmd/planapi` | W0 |
| W4 | CLI and local MCP | `cmd/iac`, `internal/cli`, `internal/mcp` | W0, W1 |
| W5 | Azure host: cloud implementation and infrastructure | `internal/cloud/azure`, `deploy/azure`, `modules/azure-*` | W0 |
| W6 | GCP host: cloud implementation and infrastructure | `internal/cloud/gcp`, `deploy/gcp`, `modules/gcp-*` | W0 |
| W7 | Cross-cloud federation, both directions; Azure state in another subscription (with W5) | `deploy/crosscloud`, `deploy/crosssub` | W5, W6 |
| W8 | Sample estate, conformance suite, end-to-end suite, consistency tests | `examples`, `modules/sample-estate-*`, `tests/conformance`, `tests/e2e`, `tests/consistency` | W2, W3, W5 or W6 |
| W9 | Hardened profiles and the Agent ID switch | `modules/*-hardened`, `modules/azure-agent-id` | W5, W6 |
| W10 | Docs, diagrams, cost tables | `docs`, `README.md` | all |

Spikes 1–13 in research.md run at the start of W2, W5, W6, W7, and W9, on real accounts.

## Complexity Tracking

| Violation | Why Needed | Simpler Alternative Rejected Because |
|-----------|------------|-------------------------------------|
| Five cloud interfaces with two implementations each | Principle V requires both hosts on one core. | A single host, which the specification's input rules out: either cloud may host the platform. |
| The hardened profiles leave two egress paths outside the allowlist: Azure's Storage and Key Vault service endpoints reach any account or vault in the region; GCP runners reach every Google API, and Secret Manager and Firestore have no network control. This was a deviation while Principle III allowed exceptions on the minimal profile only (constitution 1.3.0); since constitution 1.4.0 both are among its four documented exceptions, so it is no longer one | The service endpoints are what let the Azure storage and vault firewalls admit the runners' subnet; a GCP project without an organization has no control for either path | Private endpoints on Azure (about 22 USD a month for three, on top of the profile's fixed cost); VPC Service Controls on GCP, which need an organization (Principle VI). Accepted as limits (spec.md, Accepted limits 1); the constitution amendment that lists them (T153) was made in version 1.4.0 |

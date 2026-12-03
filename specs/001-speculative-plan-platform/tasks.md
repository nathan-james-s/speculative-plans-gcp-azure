---

description: "Task list for the Speculative Plan Platform"
---

# Tasks: Speculative Plan Platform

**Input**: Design documents from `/specs/001-speculative-plan-platform/`

**Prerequisites**: plan.md, spec.md, research.md, data-model.md, contracts/, quickstart.md

**Tests**: Included. Constitution Principle VII requires a test for every guarantee and a proof
for every third-party assumption.

**Organization**: Grouped by user story. Each task also carries a workstream tag `(W0–W10)`
from plan.md; tasks in different workstreams touch different directories and can run in
separate sessions.

## Format: `[ID] [P?] [Story] Description`

- **[P]**: can run in parallel (different files, no dependency on an unfinished task)
- **[Story]**: user story from spec.md
- **(Wn)**: workstream from plan.md
- **⚡ Spike**: must be proven on a real cloud account; numbers refer to research.md

## Phase 1: Setup (Shared Infrastructure)

**Purpose**: repository skeleton and tooling.

- [x] T001 (W0) Initialize the Go module and directory layout from plan.md (`go.mod`, `cmd/`, `internal/`, `deploy/`, `modules/`, `images/`, `policies/`, `examples/`, `tests/`, `docs/`)
- [x] T002 [P] (W0) Create `versions.env` pinning OpenTofu 1.13.9, Terragrunt 1.2.2, conftest 0.71.1, gitleaks 8.30.1, Go 1.27, and a `Makefile` with `build`, `test`, `lint`, `images`, `fmt` targets that read it
- [x] T003 [P] (W0) Add `LICENSE` (Apache-2.0), `.gitignore` entries for state, tfvars, and build output, and `.golangci.yml`
- [x] T004 [P] (W0) Add CI in `.github/workflows/ci.yml`: Go build, lint, unit tests; `terraform fmt/validate` and `tofu fmt/validate` on every root; policy tests
- [x] T005 [P] (W0) Add release workflow in `.github/workflows/release.yml`: build `planapi` and `runner` images, push to GHCR, sign with cosign, build `iac` for macOS, Linux, Windows

---

## Phase 2: Foundational (Blocking Prerequisites)

**Purpose**: shared types, the five cloud interfaces, fakes, and contract tests. Contracts in
`contracts/` are frozen at the end of this phase.

**⚠️ CRITICAL**: no user story work starts until this phase is complete.

- [x] T006 (W0) Define domain types from data-model.md in `internal/model/` (Workspace, StateLocation, TrustedIssuer, Assignment, Bundle, Run with the status transitions, OutputChunk, StructuredSummary, AuditRecord, ApprovedCatalog) with validation: workspace name "lowercase letters, digits, hyphens; 3–40 chars"; state locations may not overlap; `generate` rejected for `cloud_agent` and `service`
- [x] T007 (W0) Define the five interfaces and shared errors in `internal/cloud/iface/iface.go` per contracts/cloud-interfaces.md
- [x] T008 (W0) Write the shared contract test suite in `internal/cloud/iface/contracttest/` covering every row of "Behaviour every implementation must meet"
  - Audit 2026-11-25: the suite did not cover every row. Added: a conditional delete under concurrency, a delete racing an update, and a scan while the kind changes. The rows that are access-control properties (secret names per identity, the runner's prefix, federation) cannot run in process; the package comment now maps each to the conformance test that proves it, and spec.md "Accepted gaps" says so. Not yet run against the real Azure and GCP stores.
- [x] T009 [P] (W0) Implement in-memory fakes in `internal/cloud/memory/` and make them pass the contract suite
- [x] T010 [P] (W0) Generate Go server and client types from `contracts/plan-api.openapi.yaml` into `internal/api/gen/` with a `make generate` target
- [x] T011 [P] (W0) Implement config loading for the API and runner in `internal/config/` (host kind, store endpoints, catalog, limits; environment only, no secrets)
- [x] T012 [P] (W0) Implement structured logging and the problem+json error type with the `check` enum in `internal/apierr/`
- [x] T013 (W0) Add a local dev harness in `cmd/planapi` and `cmd/runner` that wires the in-memory fakes so the full request path runs on a laptop with no cloud (`make dev`)

**Checkpoint**: interfaces and contracts frozen; workstreams W1–W6 can start in parallel.

---

## Phase 3: User Story 2 - Plan uncommitted code and get a redacted result (Priority: P1) 🎯 MVP core

**Goal**: the cloud-neutral core: source check, runner, API, CLI, working end to end against
the in-memory fakes and a local backend.

**Independent Test**: `make dev`, then `iac plan` on a local sample unit shows the change, exit
code 2, and no planted secret.

Ordered before US1 because the deploy needs these binaries and images to exist.

### Tests for User Story 2

- [x] T014 [P] [US2] (W1) Build the source-check corpus in `tests/sourcecheck-corpus/{allowed,denied}/` with one fixture per item in research.md R2, including `.tf.json`, `.tofu` shadowing, override files, `dynamic` blocks, heredocs, and `try()` wrapping
  - Audit 2026-11-25: symlinks (R2) have no stored fixture because a bundle cannot carry one (the packer refuses them); the ten cases are built at test time and are now listed in `expected.txt`, and a test fails if one is unlisted. The corpus is now 241 denied and 9 allowed fixtures.
- [x] T015 [P] [US2] (W2) Redaction tests in `internal/redact/redact_test.go`: planted secret plain, base64, hex, URL-encoded; masked values from plan data; a bundle-supplied `.gitleaks.toml` has no effect
- [x] T016 [P] [US2] (W3) API contract tests in `internal/api/contract_test.go` against the OpenAPI document: every path, every `check` value, visibility of runs limited to requester and admins
- [x] T017 [P] [US2] (W2) Runner gate-order test in `internal/runner/gates_test.go`: no tool process starts before the source check passes; each gate failure maps to the status and `check` in contracts/runner.md

### Implementation for User Story 2

- [x] T018 [US2] (W1) Implement the HCL AST walker and allowlist engine in `internal/sourcecheck/` (native and JSON syntax; fail closed on parse errors and unknown file types; findings with file, line, rule, message)
- [x] T019 [US2] (W1) Implement the Terragrunt and OpenTofu rule sets and file-level rules in `internal/sourcecheck/rules/`, driven by ApprovedCatalog; make the corpus pass
  - Audit 2026-11-25: a bypass was found and closed. `find_in_parent_folders(name, fallback)` returned the fallback when nothing in the bundle matched, but Terragrunt goes on searching above the bundle, so a unit could read a file of the runner. A miss is now refused; a directory match and an ambiguous default name are too. Tests compare 24 calls with real `terragrunt render`. Also refused now: `data "local_command"`. Both are recorded in `docs/decisions.md`.
- [x] T020 [US2] (W1) Implement state-location extraction in `internal/locate/` for `remote_state`, `generate` backend text, and plain backend blocks; reject non-literal backend attributes; scan render stderr for errors (research.md R3, R4)
- [x] T021 [P] [US2] (W3) Implement trusted-issuer token validation and principal mapping in `internal/auth/` (JWKS caching, issuer, audience, expiry; kinds `entra`, `google`, `github`)
  - Audit 2026-11-25: the HS256 test reused an RS256 signature and proved nothing. Added real algorithm-confusion tokens (HMAC keyed with the published key, six encodings) and bad-token cases for every issuer kind, `google` included.
- [x] T022 [P] [US2] (W3) Implement authorization in `internal/authz/`: principal × workspace × operation × caller type, per-caller rate limits, quotas and concurrency caps backed by RecordStore
- [x] T023 [P] [US2] (W3) Implement bundle packing, manifest, and server-side validation in `internal/bundle/` (reject symlinks, special files, executable bits, path escapes, binaries, files over 1 MB, total cap, compression-ratio bombs; content-addressed storage)
- [x] T024 [US2] (W3) Implement run creation in `internal/api/runs.go`: dedupe by `dedupe_key`, split by workspace into a group, write Run and AuditRecord, call Dispatcher; audit rejected requests too Also write `request.json` (RunRequest) and the run's own bundle copy under `ws/<workspace>/runs/<id>/`, and emit every audit record as a structured log line as well as to the record store (FR-021, FR-050).
- [x] T025 [US2] (W3) Implement the SSE stream and result endpoints in `internal/api/events.go`: tail chunks by index, `Last-Event-ID` resume, 15-second keep-alive, end after `status` Apply the `status` chunk's RunOutcome to the run record; mark a run with no `status` chunk after its time limit `timed_out` (the runner never writes records, FR-049).
- [x] T026 [US2] (W3) Implement `whoami`, `workspaces:resolve`, bundle endpoints, and `units` in `internal/api/`; wire the server in `cmd/planapi/main.go`
- [x] T118 [US2] (W3) Request hardening in `internal/api/middleware.go`: authenticate before reading a body, cap body sizes per route, per-IP pre-authentication rate limit, never log tokens or bundle content (FR-055)
- [x] T027 [US2] (W2) Implement environment lockdown in `internal/runner/lockdown.go` (fixed HOME, platform CLI config with mirror only, strip `TF_CLI_ARGS*`, `TF_PLUGIN_CACHE_DIR`, `TF_LOG*`, `TG_*`, non-root tool user)
  - Audit 2026-11-25: conftest was started as root, not as the tool user. Fixed: it runs as the tool user with an unwritable home; the image build fails if that user cannot read the policy or can write it; the lockdown test no longer exempts it.
- [x] T028 [US2] (W2) Implement the gate pipeline in `internal/runner/pipeline.go` per contracts/runner.md steps 1–12, using `sourcecheck`, `locate`, and the cloud interfaces Input is `request.json` and `bundle.tar.zst` from the run prefix; use `wire.RunnerHost` (no record store, no dispatcher); validate the run ID format and refuse a request for another workspace; report only through the final `status` chunk.
- [x] T029 [US2] (W2) Implement tool execution in `internal/runner/exec.go`: single unit and `--all` invocations from research.md R10, `-lock=false -input=false`, run timeout, progress chunks from the machine-readable event stream with addresses and counts only
- [x] T030 [US2] (W2) Implement the no-state path in `internal/runner/nostate.go`: `StateExists` check and working-copy rewrite to an in-run local backend (research.md R8)
- [x] T031 [US2] (W2) Implement `internal/summary/`: plan text and StructuredSummary from `show -json` using sensitivity masks and provider-schema sensitivity; length limits; values as data
- [x] T032 [US2] (W2) Implement `internal/redact/`: scrub set from loaded secrets and masked values with encodings; gitleaks wrapper with platform config, cwd outside the bundle, `--ignore-gitleaks-allow`
- [x] T033 [US2] (W2) Implement the adopter plan-policy step with conftest on plan JSON in `internal/runner/policy.go`, and a starter policy with tests in `policies/plan/`
- [x] T034 [US2] (W2) Build the runner image in `images/runner/Dockerfile` with pinned tools and a provider mirror generated from `images/runner/providers.hcl`; wire `cmd/runner/main.go`
- [x] T035 [P] [US2] (W3) Build the API image in `images/planapi/Dockerfile`
- [x] T036 [US2] (W4) Implement CLI core in `cmd/iac/`: config, `login` (interface only; host flows land in US1), `whoami`, API client, exit codes from contracts/cli-mcp.md
  - Audit 2026-11-25: exit code 130 was returned only while following a run. Every command now exits 130 when interrupted. The command files named `cmd/iac/*.go` in this and the following tasks are in `internal/cli/`; `cmd/iac` holds `main.go` (plan.md).
- [x] T037 [US2] (W4) Implement `iac check` and `iac plan` in `cmd/iac/plan.go`: local source check, local resolution with the fallbacks in contracts/cli-mcp.md, bundle upload of unseen content, stream rendering, `--all`, `--fast`, `--workspace`, `--json`
  - Audit 2026-11-25: added a test that `--fast` reaches the run request.
- [x] T038 [P] [US2] (W4) Implement `iac attach`, `status`, `result`, `units` in `cmd/iac/`
- [x] T039 [US2] (W8) Add a local sample unit with a planted secret under `examples/sample-estate/local/` and an end-to-end test in `tests/e2e/local_test.go` covering US2 scenarios 1–7 against the dev harness

**Checkpoint**: the whole request path works locally with fakes.

---

## Phase 4: User Story 1 - Deploy to a fresh account with one apply (Priority: P1) 🎯 MVP

**Goal**: one apply per host produces a working platform, a first workspace, and the sample
estate.

**Independent Test**: quickstart.md section 1 on an empty subscription and an empty project.

### Spikes for User Story 1

- [x] T040 [US1] (W5) ⚡ Spike 4: event-driven Container Apps job with a managed-identity queue scaler through Terraform; record the result in `docs/spikes/azure-job-scaler.md`
- [x] T041 [P] [US1] (W6) ⚡ Spike 5: per-job `jobsExecutorWithOverrides` grant and zero retries on Cloud Run jobs; record in `docs/spikes/gcp-job-exec.md`
- [x] T042 [US1] (W5) ⚡ Spikes 1 and 10 (Azure): read-only plan with `-lock=false`, with and without state; minimal read roles for the sample estate; record in `docs/spikes/azure-readonly-plan.md`
- [x] T043 [P] [US1] (W6) ⚡ Spikes 1 and 10 (GCP): same on GCS with a managed folder; record in `docs/spikes/gcp-readonly-plan.md`
- [x] T116 [P] [US1] (W5) ⚡ Spikes 12 and 13: assign an app role on an owned application with the deployer's permission; confirm Container Apps ingress IP restrictions carry no extra cost; record in `docs/spikes/azure-identity-ingress.md`

### Implementation for User Story 1: Azure host (W5)

- [x] T044 [P] [US1] (W5) Implement `internal/cloud/azure/`: Dispatcher (Storage Queue), RecordStore (Table Storage), BlobStore, SecretStore (Key Vault), RunnerIdentity; pass the contract suite against real services in an integration test Runner-side construction must not create a record-store client.
- [x] T045 [US1] (W5) Implement `modules/azure-platform/`: resource group, storage account (tables, containers, queues), Key Vault, Log Analytics, Container Apps environment, API app with its identity and least-privilege roles, Entra app registration (API plus CLI and agent public clients) Hardening (FR-052–FR-057): storage with shared-key access disabled, no public access, TLS 1.2 minimum, lifecycle rules for retention, diagnostic settings to Log Analytics with a daily cap; Key Vault in role-based mode with `key_vault_purge_protection`; app registration single-tenant with assignment required and no client secret; API `api_max_instances` and optional `api_allowed_cidrs`; images by digest; `tags` on every resource; optional subscription `budget`.
  - Audit 2026-11-25: six settings had no test that failed when flipped (retention rule off, a log category dropped, the vault's log setting retargeted, a client secret added, the budget not created, an API role on the vault). Each now fails a test with both tools.
- [x] T046 [US1] (W5) Implement `modules/azure-workspace/`: managed identity, event job on its own queue, Blob Data Reader on state (container or ABAC prefix), `Reader` plus custom plan-reader role with `extra_read_actions`, platform-storage roles from "What the runner's identity may do", registry and assignment records Runner blob access is an ABAC-conditioned custom role limited to `ws/<workspace>/`: read, and create-only under `out/`; no Table Storage role at all; Key Vault access granted per secret (FR-049, FR-050).
  - Audit 2026-11-25: the settings were right but four breaks passed every offline test (a Table Storage role added, AND changed to OR in the condition, the negation dropped, the built-in contributor role swapped in). The tests now pin the runner's exact roles and the whole condition; each break fails with both tools.
- [x] T047 [US1] (W5) Implement `deploy/azure/`: variables and outputs from contracts/deploy-variables.md, plan-time validation, `example.tfvars`
- [x] T048 [P] [US1] (W8) Implement `modules/sample-estate-azure/` and `examples/sample-estate/azure/`: state container, a stand-in apply identity, Terragrunt and plain units, a unit with no state, a planted secret in state
- [x] T049 [US1] (W4) Implement Azure sign-in in `cmd/iac/login_entra.go`: loopback PKCE and device code, token cache Device code only when the deployment sets `enable_device_code_login`.

### Implementation for User Story 1: GCP host (W6)

- [x] T050 [P] [US1] (W6) Implement `internal/cloud/gcp/`: Dispatcher (job execution with overrides), RecordStore (Firestore), BlobStore (Cloud Storage), SecretStore (Secret Manager), RunnerIdentity; pass the contract suite in an integration test Runner-side construction must not create a record-store client.
- [x] T051 [US1] (W6) Implement `modules/gcp-platform/`: required APIs, Firestore, buckets, API service with its service account, VPC with Direct VPC egress and firewall rules for the minimal profile Hardening (FR-052–FR-056): buckets with uniform bucket-level access, public access prevention, lifecycle rules; Data Access audit logs for Cloud Storage and Secret Manager; a custom VPC (never the default network) with denied egress logged; log ingestion cap; `api_max_instances`; images by digest; labels on every resource.
  - Audit 2026-11-25: wording corrected to what exists. There is no log ingestion cap: Cloud Logging has none a project can set, and the root refuses any `log_daily_cap_gb` but 1 (`docs/decisions.md`). Denied egress is visible in the subnets' VPC Flow Logs, since firewall rules logging does not support Direct VPC egress. Labels are on every resource that can carry one. The API identity's exact roles are now pinned by a test.
- [x] T052 [US1] (W6) Implement `modules/gcp-workspace/`: service account, job, Object Viewer on the managed folder, read roles from research.md R27, platform-storage roles, registry and assignment records Runner bucket access is a managed folder at `ws/<workspace>/` with object read and create-only; no Firestore role at all; Secret Manager access granted per secret (FR-049, FR-050).
  - Audit 2026-11-25: wording corrected: the read role is on the `ws/<workspace>/` managed folder; create is a bucket-level grant with a condition; a state location with an empty prefix gets Object Viewer on the bucket. The create condition now admits only `ws/<workspace>/runs/<one segment>/out/` (not yet applied on a real project: T197). "No Firestore role" had no offline test; the tests now pin every grant the module makes.
- [x] T053 [US1] (W6) Implement `deploy/gcp/`: variables and outputs from contracts/deploy-variables.md including optional `oauth_client_id`, plan-time validation, `example.tfvars`
- [x] T117 [P] [US1] (W5) Implement `image_mirror` in `modules/azure-platform/` (container registry in the adopter's subscription) and `modules/gcp-platform/` (Artifact Registry remote repository) (FR-054)
- [x] T054 [P] [US1] (W8) Implement `modules/sample-estate-gcp/` and `examples/sample-estate/gcp/` mirroring T048
- [x] T055 [US1] (W4) Implement GCP sign-in in `cmd/iac/login_google.go`: `gcloud` identity token by default, loopback PKCE when `oauth_client_id` is set

### Tests for User Story 1

- [x] T056 [US1] (W8) End-to-end deploy test in `tests/e2e/deploy_test.go`: apply, smoke plan, destroy, on each host with Terraform and with OpenTofu; assert nothing remains after destroy and no resource is above subscription or project scope
  - Audit 2026-11-25: the test is `tests/e2e/deploy_azure_test.go` and `deploy_gcp_test.go`, with shared helpers in `deploy_test.go`. The GCP leftover check now covers every resource type the deployment creates (a test fails on an uncovered type) and reports the documented survivors by name. Not yet run on a real project (T197).
- [x] T057 [P] [US1] (W5) Preflight in `deploy/azure/preflight.tf` and `deploy/gcp/preflight.tf` that fails early with the name of a missing right

**Checkpoint**: quickstart sections 1 and 2 pass on both hosts.

---

## Phase 5: User Story 3 - Prove the guarantees hold (Priority: P1) 🎯 MVP

**Goal**: a conformance suite that attacks every guarantee on a live deployment.

**Independent Test**: `go test ./tests/conformance/... -host <host>` reports FR-010 to FR-020
as held.

- [x] T058 [US3] (W8) Conformance harness in `tests/conformance/harness.go`: reads deploy outputs, obtains tokens for a caller and for a plan identity, writes a report mapping each test to an FR
- [x] T059 [P] [US3] (W8) `tests/conformance/readonly_test.go`: plan identity can't lease or write a blob, create a lock object, write state, or change a resource, with locking flags removed (FR-010)
- [x] T060 [P] [US3] (W8) `tests/conformance/concurrency_test.go`: plan during a held lock; 200 concurrent runs; apply unaffected (FR-010, SC-005)
- [x] T061 [P] [US3] (W8) `tests/conformance/caller_access_test.go`: caller identity denied on state, secrets, queues, platform storage (FR-011)
- [x] T062 [P] [US3] (W8) `tests/conformance/sourcepolicy_test.go`: submit every `denied/` corpus fixture through the API and assert rejection before execution (FR-014)
- [x] T063 [P] [US3] (W8) `tests/conformance/location_test.go`: bundle pointing at another workspace's state denied; forged workspace claim denied (FR-012, FR-015)
- [x] T064 [P] [US3] (W8) `tests/conformance/secrets_test.go`: planted secret, plain and encoded, absent from every chunk kind across plan, drift, and generate; no plan file or raw plan data in storage after a run (FR-018, FR-019, SC-004)
  - Audit 2026-11-25: the generate leg could not reach a secret; it now imports resources that carry the planted secret. Every chunk kind must be seen, a secret split into characters is detected, and stored objects are searched at any depth. Live parts not yet run (T197).
- [x] T065 [P] [US3] (W8) `tests/conformance/egress_test.go`: non-allowlisted destination unreachable from a runner; reported as "documented exception" on Azure minimal (FR-016)
- [x] T066 [P] [US3] (W8) `tests/conformance/visibility_audit_test.go`: another caller can't read a run; every request including rejected ones has an audit record (FR-020, FR-021, SC-010)
  - Audit 2026-11-25: now also asserts the records for a bundle upload, the first read of a result, a run the runner denied, a malformed request and a run of an unknown bundle. Live parts not yet run (T197).
- [x] T119 [P] [US3] (W8) `tests/conformance/runner_isolation_test.go`: with a runner identity, reading or writing the record store is denied; reading `content/` or another workspace's prefix is denied; overwriting or deleting an output chunk is denied (FR-049, FR-050)
- [x] T120 [P] [US3] (W8) `tests/conformance/platform_hardening_test.go`: shared-key and anonymous access to platform storage refused; an audit event for a rejected request is present in the host's logging service; a read of sample-estate state appears in access logs (FR-021, FR-051, FR-052)
- [x] T067 [US3] (W8) Permission drift check in `tests/conformance/cmd/permcheck/`: fails if any plan identity has a write, lock, or cross-workspace permission, any caller can reach state or secrets, or any long-lived cross-cloud credential exists; scheduled workflow in `.github/workflows/permcheck.yml` (FR-048) Also fails if any runner identity can reach the record store or another workspace's prefix, or if any platform identity has a key or client secret.

**Checkpoint**: MVP. Deploy, plan, and proof on both hosts, minimal profile.

---

## Phase 6: User Story 4 - Other-cloud state and mixed repos (Priority: P2)

**Goal**: either host plans state in the other cloud with federation only.

**Independent Test**: quickstart.md section 4.

- [x] T068 [US4] (W7) ⚡ Spike 2: Azure managed identity to GCP from a Container Apps job (issuer string, audience, URL-sourced credential file); record in `docs/spikes/azure-to-gcp.md`
- [x] T069 [P] [US4] (W7) ⚡ Spike 3: Google service account to Azure from a Cloud Run job (ID token audience, federated credential, token file); record in `docs/spikes/gcp-to-azure.md`
- [x] T070 [US4] (W7) Implement `deploy/crosscloud/azure-host-gcp-state/`: pool and provider, per-workspace read-only service accounts, single-subject bindings, managed-folder and read roles Restrict the audience application to runner identities with an app role and assignment required (FR-057).
- [x] T071 [P] [US4] (W7) Implement `deploy/crosscloud/gcp-host-azure-state/`: per-workspace managed identity, federated credential, Blob Data Reader and read roles
- [x] T072 [US4] (W5) Implement `PrepareGCP` in `internal/cloud/azure/identity.go` and the `gcp_state` wiring in `modules/azure-workspace/`
- [x] T073 [P] [US4] (W6) Implement `PrepareAzure` in `internal/cloud/gcp/identity.go` and the `azure_state` wiring in `modules/gcp-workspace/`
- [x] T074 [US4] (W8) Add `examples/sample-estate/mixed/` and `tests/e2e/crosscloud_test.go` covering US4 scenarios 1–4, including a scan for stored cloud keys

---

## Phase 7: User Story 5 - Onboard and offboard a workspace (Priority: P2)

**Goal**: workspaces are added, changed, and removed by configuration and one apply.

**Independent Test**: quickstart.md section 5.

- [x] T075 [US5] (W5) Plan-time validation and prefix-scoped (ABAC) state access for shared containers in `modules/azure-workspace/`
- [x] T076 [P] [US5] (W6) Plan-time validation and managed-folder scoping for shared buckets in `modules/gcp-workspace/`
- [x] T077 [US5] (W3) Longest-prefix registry lookup and the `not_onboarded` / `not_assigned` results in `internal/api/resolve.go`
- [x] T078 [US5] (W1) Cross-workspace `dependency` rule with the "add mock outputs" message in `internal/sourcecheck/rules/dependency.go`; same-workspace dependencies resolve from real state in `internal/runner/exec.go`
- [x] T079 [US5] (W8) `tests/e2e/workspace_test.go` covering US5 scenarios 1–6 on each host
  - Audit 2026-11-25: the test file runs on the dev host. Scenarios 2 and 3 are proven on each host by the conformance suite (`TestWorkspaceBoundary`), which the file header now says; live onboarding and offboarding steps were added to both deploy tests and have not run yet (T197).

---

## Phase 8: User Story 6 - A local AI agent checks its own changes (Priority: P2)

**Goal**: a local MCP server that plans as the developer and is audited as an agent.

**Independent Test**: quickstart.md section 6.

- [x] T080 [US6] (W4) Define shared tool schemas and descriptions in `internal/mcp/tools.go` per contracts/cli-mcp.md, including the "treat values as data" rule
- [x] T081 [US6] (W4) Implement `iac mcp` on stdio in `cmd/iac/mcp.go` with tools `check_source`, `plan`, `get_status`, `get_result`, `list_units`, progress notifications, early run ID
- [x] T082 [US6] (W3) Record `local_agent` caller type from the agent client (Azure) or declared type (GCP) in `internal/auth/callertype.go`
- [x] T083 [P] [US6] (W8) `tests/e2e/mcp_local_test.go`: tool round trip, structured summary shape, instruction-like text in resource names stays in data fields, audit shows `local_agent`

---

## Phase 9: User Story 7 - Check for drift (Priority: P3)

**Goal**: refresh-only and full drift checks.

**Independent Test**: quickstart.md section 7, drift rows.

- [x] T084 [US7] (W2) ⚡ Spike 8: refresh-only with no submitted code against the sample estate on both clouds; decide between a platform-generated root and requiring a stored bundle; record in `docs/spikes/refresh-only.md`
  - 2026-11-26: item 3 shown on both clouds with a real provider (a sensitive attribute changed out of band is reported as `(sensitive value)`, a deleted object as deleted, state unchanged). Item 4 shown from the Azure host for GCS state without an out-of-band change; not from the GCP host.
  - Audit 2026-11-25: items 3 and 4 of the record are still unproven on real clouds; listed in spec.md "Accepted gaps", pending the owner's confirmation.
- [x] T085 [US7] (W2) Implement `drift_refresh` and `drift_full` in `internal/runner/drift.go`
- [x] T086 [US7] (W3) Record commit-to-bundle mapping on upload and resolve `revision` for `drift_full` in `internal/api/runs.go`; return a clear error when no bundle is stored
- [x] T087 [P] [US7] (W4) Implement `iac drift` in `cmd/iac/drift.go` and the local `drift_check` tool in `cmd/iac/mcp.go`
- [x] T088 [P] [US7] (W8) `tests/e2e/drift_test.go` covering US7 scenarios 1–3

---

## Phase 10: User Story 8 - Generate code for existing resources (Priority: P3)

**Goal**: import/generate for developers and local agents.

**Independent Test**: quickstart.md section 7, generate row.

- [x] T089 [US8] (W2) ⚡ Spike 9: sensitive and write-only attributes in generated configuration; record in `docs/spikes/generate-config.md`
  - 2026-11-26: generate ran with `azurerm_key_vault_secret` and `google_secret_manager_secret_version` on real clouds: the sensitive attribute became a sensitive variable reference and the value appeared nowhere. For both types the configuration OpenTofu generates then fails its own validation, which the result explains. T198 stays open for the test mirror.
  - Audit 2026-11-25: generate has run with `terraform_data` on real clouds and `random_password` locally, never with `azurerm` or `google`; listed in spec.md "Accepted gaps", pending the owner's confirmation.
- [x] T090 [US8] (W2) Implement `generate` in `internal/runner/generate.go`: generated files stripped of comments, sensitive attributes replaced with variable references or placeholders, redacted; state never written
- [x] T091 [US8] (W3) Enforce operation by caller type for `generate` in `internal/authz/` with the `operation_not_allowed` problem
- [x] T092 [P] [US8] (W4) Implement `iac generate` in `cmd/iac/generate.go` and the local `generate_config` tool
- [x] T093 [P] [US8] (W8) Add `examples/sample-estate/*/import-example/` and `tests/e2e/generate_test.go` covering US8 scenarios 1–3
  - Audit 2026-11-25: the e2e test now reads the provider's schema and asserts no sensitive attribute is written in clear. The replacement by a variable reference is still proven only on imitated output: no provider in the mirror has a settable sensitive attribute (T198).

---

## Phase 11: User Story 9 - Cloud agents and scheduled services (Priority: P3)

**Goal**: non-human callers with no stored secrets, quotas, remote tools, and the Agent ID
switch.

**Independent Test**: quickstart.md section 7, cloud agent, service caller, and remote tool rows.

- [x] T094 [US9] (W3) GitHub issuer support in `internal/auth/github.go`: match on repository ID and owner ID; accept legacy and immutable subject formats
- [x] T095 [P] [US9] (W3) Service-caller quotas and concurrency caps that can't starve interactive runs in `internal/authz/quota.go`
- [x] T096 [US9] (W3) Remote MCP endpoint in `internal/api/mcp.go` over streamable HTTP behind bearer validation: `get_status`, `get_result`, `list_units`, `start_full_drift`; no tool accepts file content
- [x] T097 [P] [US9] (W5) Wire `trusted_github_repositories` and `service_callers` into `deploy/azure/` and `deploy/gcp/`
- [x] T098 [US9] (W9) ⚡ Spike 11: provision an Entra Agent ID blueprint and agent identities from Terraform with both tools; record in `docs/spikes/agent-id.md`
  - 2026-11-26: the Agent ID objects were created and destroyed with Terraform as well (a root with the module alone, and the full deploy test).
  - Audit 2026-11-25: the objects were created with OpenTofu only, not "with both tools"; listed in spec.md "Accepted gaps", pending the owner's confirmation.
  - Closed by T166 (2026-11-24): the objects were created on a real tenant on 2026-11-23 and a real agent identity token was accepted on 2026-11-24; `docs/spikes/agent-id.md` records both.
- [x] T099 [US9] (W9) Implement `modules/azure-agent-id/` and the `enable_agent_id` and `agent_sponsors` variables in `deploy/azure/` (off by default; one agent identity per workspace with a sponsor)
- [x] T100 [US9] (W3) Accept agent-identity tokens in `internal/auth/entra.go` (`azp` as principal, identity type claim) and map them to `cloud_agent`
- [x] T101 [P] [US9] (W8) Add `examples/github-cloud-agent/` (workflow) and `examples/drift-scheduler/` (sample service caller)
- [x] T102 [US9] (W8) `tests/e2e/nonhuman_test.go` covering US9 scenarios 1–5
  - Done 2026-11-26: a real GitHub Actions job on this repository called a real deployment of each host with its own OIDC token: recorded as `cloud_agent`, plans ran, and a plan in another workspace, `generate`, a drift check of a commit the token does not name, and a token for another audience were refused. Not run: a drift check that succeeds from GitHub (needs the workflow on the default branch); in spec.md "Accepted gaps".
  - Audit 2026-11-25: the repository is on GitHub (private). What is left needs a deployment that trusts it: a real GitHub Actions token against the API.
  - Still open 2026-11-24: a real Entra agent token and both interactive sign-ins have run; a real GitHub Actions token has not (needs the repository on GitHub, T158).

---

## Phase 12: User Story 10 - Hardened profile (Priority: P3)

**Goal**: name-based egress allowlist and network-restricted storage and secrets, under the
idle cost limit.

**Independent Test**: quickstart.md section 8.

- [x] T103 [US10] (W9) ⚡ Spike 7: Azure hardened network (service endpoints on the delegated subnet, route to a name-allowlisting proxy VM, measured idle cost); record in `docs/spikes/azure-hardened.md`
  - Audit 2026-11-25: the idle cost is computed from list prices, not measured, and is about 55 USD a month at the size that ran; in spec.md "Accepted gaps".
- [x] T104 [P] [US10] (W9) ⚡ Spike 6: FQDN rules on Cloud Run Direct VPC egress in a project with no organization; fallback to IP-range rules; record in `docs/spikes/gcp-hardened.md`
- [x] T105 [US10] (W9) Implement `modules/azure-hardened/` and the `profile = "hardened"` wiring in `deploy/azure/` The proxy VM has no public IP, no SSH, automatic OS patching, and a boot-time configuration only.
- [x] T106 [P] [US10] (W9) Implement `modules/gcp-hardened/` and the `profile = "hardened"` wiring in `deploy/gcp/`
- [x] T107 [US10] (W8) Run the end-to-end and conformance suites on the hardened profile of each host; add hardened-only assertions to `tests/conformance/egress_test.go`
  - Done 2026-11-24: both hosts' hardened profiles ran the suites with the warm runner on (Azure 424 of 429 held, 0 violated; GCP 388 of 403 held, the 1 violated being the deployer left in `admins`, held on re-run).

---

## Phase 13: Polish & Cross-Cutting Concerns

- [x] T108 [P] (W10) Write `README.md`: what it is, the guarantees, a five-minute path per host
- [x] T109 [P] (W10) Write `docs/deploy-azure.md` and `docs/deploy-gcp.md` including required rights, the GCP sign-in options, and the Agent ID switch
- [x] T110 [P] (W10) Write `docs/security-model.md`: threat table, redaction layers, residual risks, every difference between profiles, the Azure minimal egress exception
- [x] T111 [P] (W10) Write `docs/cost.md` with measured idle and per-plan cost for each host and profile (SC-008)
  - Closed by T163: every figure is stated as computed from list prices with its date; no bill was read (Cost Management showed no rows during the runs), which the page says.
- [x] T112 [P] (W10) Write `docs/operations.md`: onboarding workspaces, third-party credentials, extra read actions, building custom images, tool version overrides
- [x] T121 [P] (W10) Write `docs/deploy-production.md`: keyless deploy from CI with OIDC, a narrower deployer role than Owner, a remote backend for the deployment's own state, a dedicated subscription or project, how workload owners grant read access to plan identities, and how to log access to adopter-owned state storage (FR-058)
- [x] T122 [P] (W0) Scan built images for known vulnerabilities in `.github/workflows/release.yml` and fail on critical findings (FR-054)
- [x] T123 (W0) Pin GitHub Actions to commit hashes, add `make vulncheck` to CI, build provenance to the release workflow, `.github/CODEOWNERS`, and `.github/dependabot.yml` (FR-054)
- [x] T113 [P] (W10) Architecture, request-sequence, and runner-gate diagrams in `docs/diagrams/`
- [x] T114 (W8) Measure SC-001, SC-002, and SC-005 on both hosts and record results in `docs/validation.md`
  - Closed by T157: the Azure warm clause was measured on 2026-11-23 (12 back-to-back and spaced runs, every first line within 60 s).
- [x] T115 (W10) Run every section of quickstart.md on both hosts and fix any drift between the docs and the product
  - Done 2026-11-26: the cloud agent row ran from a real GitHub Actions job and the service caller row from a real workload identity on both hosts (the drift scheduler, including the quota refusal). Azure hardened was walked for sections 2 and 4–7; section 5 gained a sentence on a caller left with one workspace.
  - Audit 2026-11-25: left: the cloud agent row and the service caller row of section 7, on a real deployment; they no longer wait on the repository.
  - Still open 2026-11-24 with T158: the GitHub sections of the quickstart need the repository on GitHub.

---

## Phase 14: Audit remediation

**Purpose**: close the findings and decisions of the independent audit of 2026-11-22. Each
task lists what "done" means. A task marked ⚡ needs a real deployment; a task marked 👤 needs
an action by the owner first. Where something cannot be tested (no access, or cost), the task
says so and the gap is recorded in spec.md under "Accepted gaps".

Re-opened by the audit: T098 (no Agent ID object was ever created; closed by T166), T102 (no
real issuer; open with T158), T111 ("measured" was list-price arithmetic; closed by T163),
T114 (Azure warm clause not measured; closed by T157), T115 (quickstart parts never run;
open with T158).

### Source check (W1)

- [x] T124 (W1) Make the source check independent of the checker's virtual root in `internal/sourcecheck/rules/`: a value derived from a path function is unknown, both arms of a conditional on an unknown are checked, and `disable`/`enabled` flags that are unknown are treated as both true and false
  - Done when: the eight evasion bundles from the audit (generate with `disable`, `terraform.source`, `get_env`, `file`, `dependency.enabled`, each switched on the root prefix) are in the denied corpus and are refused; a `generate` block's `contents` is checked whatever `disable` evaluates to; a test fails if any rule's verdict depends on the virtual root's text; the allowed corpus still passes.
- [x] T125 (W2) Check generated code after generation in `internal/runner/`: after Terragrunt has written its files and before `init`, run the OpenTofu rules over the unit's working directory, for every unit, with or without `terraform.source`
  - Done when: an e2e test with real Terragrunt shows a unit whose generated file calls `nonsensitive()`, overrides a provider endpoint, or reads `data "http"` from an unapproved host is denied with `source_policy` before any provider starts; a unit with ordinary generated backend and provider files still plans.
- [x] T126 (W8) ⚡ Add the checker-evasion bundles to the conformance suite's source-policy attacks and run them on both hosts
  - Done 2026-11-24: all 234 denied fixtures, 67 of them checker evasions, held through the API on both hosts' hardened profiles.
  - Suite code done 2026-11-22: every denied fixture is sent through the API, and a test fails if one is not. Left: the live runs.
  - Done when: every evasion attempt is recorded as held on Azure and GCP, and the results are in `docs/validation.md`.
- [x] T127 (W1) Model `get_original_terragrunt_dir()` as the consuming unit's directory in included and read files (`rules/eval.go`)
  - Done when: a corpus fixture that escapes the bundle through a shared file is refused, and a test compares the checker's value with real `terragrunt render` for a unit, an included file, and a file read with `read_terragrunt_config`.
- [x] T128 (W1) Refuse data sources that return the content of stored objects or secrets (bucket and blob object content, secret versions, Key Vault secrets and certificates, remote state), with `catalog.data_source_allowlist` to permit named types
  - Audit 2026-11-25: the allowlist was tested only through a field production does not use; a test now goes through the catalog.
  - Checked 2026-11-24: both roots, the deployment contract and `docs/decisions.md` carry the setting; root tftests cover it.
  - Checker side done 2026-11-22 (42 refused types, each with a fixture; the catalog model carries the allowlist). Left: the setting in both roots, the `login_config` output and the deployment contract.
  - Done when: each refused type has a denied-corpus fixture; a type named in the allowlist passes; the default list and the reason are in `docs/decisions.md`; `contracts/deploy-variables.md` and both roots carry the new setting.

### Runner (W2)

- [x] T129 (W2, W5) Azure warm runner: hide the queue message, claim the run, then delete the message; a claim that fails for any reason other than "already claimed", or an instance stopped before the claim, leaves the message to reappear for the job
  - Audit 2026-11-25: a lost-run case was found and fixed: a claim that was written but reported an error is now read back and owned. Left: a create that lands, reports an error, and whose read-back also fails (T199).
  - Shown on a real deployment 2026-11-23 (T157): a message held and never claimed reappeared with delivery count 1 and the run was executed once, by the job.
  - Done when: unit tests show the message survives a failed claim and a stop between receive and claim, and is deleted only after the claim; an e2e test on the dev host shows such a run is executed exactly once by the fallback; `contracts/runner.md` says so; ⚡ shown once on a real deployment by stopping the warm instance mid-receive (T157).
  - Offline part done 2026-11-22; the check on a real deployment is in T157. The job path has the same order (delete, then claim) when claims are on; T188.
- [x] T130 (W2) Plan policy fails closed: with blocking on, a missing, unreadable, or empty policy directory fails the run; with blocking off it writes a log line and a `policy` chunk saying it was skipped
  - Done when: tests cover the three directory states for both settings.
- [x] T131 (W2) Run gitleaks through the tool runner as the tool user, and state in `contracts/runner.md` that it may run before the source check because it reads only text the runner wrote
  - Audit 2026-11-25: the test of the scanner's identity never ran in CI. `make test-root` now runs every root-only test and fails unless each one ran and passed; a test keeps its list complete.
  - Done when: a test shows the scanner's process has the tool user's identity and environment, and the "no tool before the source check" test covers the real invocation path.
- [x] T132 (W2) Always report a run's end: a failed progress write no longer blocks the final `status` chunk, and the final write uses its own short-lived context with retries after cancellation
  - Done when: tests inject one failing progress write, and a cancellation mid-plan, and the `status` chunk is written in both.
- [x] T133 (W2) Bound tool and bundle input: a cap on one event-stream line, and directory entries counted against the bundle's file limit
  - Done when: tests show an over-long line and a bundle of directories only are refused with a clear error and bounded memory.
- [x] T134 (W2) Pass modules downloaded while a dependency is initialised through the downloaded-code check
  - Done when: an e2e test with a dependency whose module source is unapproved is denied; if Terragrunt's cache layout makes this impossible, the test documents the attempt and the residual risk is recorded in `docs/security-model.md` and spec.md "Accepted gaps".
- [x] T135 (W2) Redaction: collect the keys of sensitive maps; list the remaining limits (values under 6 bytes, sensitive booleans, uncommon encodings) in `docs/security-model.md`
  - Audit 2026-11-25: the remaining limits were missing from `docs/security-model.md`; added on the documentation branch.
  - Done when: a test shows a sensitive map key copied into an unmasked attribute is scrubbed, and each documented limit has a test that pins today's behaviour.
- [x] T136 (W2, W8, W10) Third-party credentials as `TF_VAR_*`: recommend provider environment variables in `docs/operations.md`, state next to the `TF_VAR_` option that any developer of the workspace can read such a value, and warn at plan time when a credential is mapped to a `TF_VAR_` name
  - Audit 2026-11-25: the docs said only the Azure root warns; corrected on the documentation branch, with a plain recommendation.
  - Checked 2026-11-24: both roots warn (tftest) and `tests/e2e/credentials_test.go` pins the limit.
  - Root warnings and the e2e tests done 2026-11-22.
  - Done when: both roots emit the warning (tftest); an e2e test shows a transformed `TF_VAR_` credential reaching output (pinning the documented limit) and a provider-environment credential not reachable from HCL.

### Plan API (W3)

- [x] T137 (W3) Audit on failure paths: every 5xx response is audited; a run is never left without a `run_start` record; a dispatch error that may have been accepted leaves the run queued for the sweep, not rejected; the first-read record is stored before output is sent
  - Done when: tests inject a failing index write, an ambiguous dispatch error, and a failing audit store on first read, and assert the records and the run's state in each.
- [x] T138 (W3) Cap stored refusals per signed-in caller without an assignment, with one summary record once the cap is reached; correct `docs/decisions.md` on what is stored
  - Done when: a test sends 1,000 refused requests as one unassigned principal and counts a bounded number of records plus a summary; the cap is a recorded default.
- [x] T139 (W3, W5, W6) Make the number of trusted proxy hops a setting (`SPECPLAN_TRUSTED_PROXY_HOPS`), set by each host's Terraform to what its front end adds
  - Live check done on both hosts (minimal 2026-11-23, hardened 2026-11-24): two addresses get separate limits and a forged header buys nothing.
  - Go side done 2026-11-22 (default 1 on both hosts). Left: both modules set it explicitly, and the live check; Cloud Run's use of the header is not documented by Google, so the GCP value rests on that check.
  - Done when: tests cover 0, 1 and 2 hops and a forged header; both modules set it; ⚡ a live check on each host shows two clients get separate limits (with the next deployment).
- [x] T140 (W3) Reserve the caller's quota before reading a bundle into memory
  - Done when: a test shows requests over the concurrency cap are refused before their body is read.
- [x] T141 (W3, W4) Replace the 2-minute whole-request read timeout with a header timeout and a body deadline sized for the largest bundle, in the API and the CLI
  - Done when: a test uploads a maximum-size bundle over a throttled connection and succeeds; a stalled upload is still cut off.
- [x] T142 (W3) Declare `500` on every operation and the caller-type header as a parameter in `contracts/plan-api.openapi.yaml`; make the contract test fail on any undocumented status
  - Audit 2026-11-25: two undocumented answers were reachable (413 on a GET with a large body, 415 from the remote tools endpoint). Both now give a documented problem response, and the contract test provokes large bodies and wrong headers on every operation.
  - Done when: generated code is regenerated and the contract test fails when a handler returns a status the contract lacks.

### Infrastructure (W5, W6)

- [x] T188 (W2, W5) Azure job path with claims on: hold the message, claim, then delete, as the warm path does, so a job whose claim fails for a reason other than "taken" does not lose the run
  - Audit 2026-11-25: see T129: the same fix covers the job path.
  - Done when: unit and e2e tests show the run is executed once after a failed claim; without claims the job keeps deleting first.
- [x] T187 (W5, W6, W3) Add a "nothing was started" error to the Dispatcher contract (`internal/cloud/iface`), returned by each host only when it is certain no runner started; the API rejects a run only on that error and leaves every other failed dispatch queued for the sweep. Also check on a real deployment whether either host's front end cuts off a long upload before the API's own body deadline ⚡
  - Reviewed 2026-11-24: the integration contract suites ran on both real hosts (2026-11-23), both upload limits are recorded, and the three Azure queue questions are answered in `docs/validation-azure.md` (the scaler counts held messages, a claim takes under a second, the queue reports deliveries).
  - 2026-11-24: the upload limit and the parts upload were confirmed on both hardened front ends (Azure: a 64 MiB bundle over 333 s accepted; GCP: 49 MiB in three parts).
  - Code part done 2026-11-22 (`ErrNotStarted` on all three hosts, the API's own classifier removed). Left for a real deployment: the integration contract suites on Azure and GCP, each front end's upload limit, and on Azure how the job scaler counts held messages, whether 30 s is enough to claim, and the queue's delivery count.
  - Done when: the shared contract suite covers the error on all three hosts, the API's own classifier of host errors is removed, and the upload limit of each front end is recorded.
- [x] T143 (W5) ⚡ Azure read scopes: refuse a read scope that is the platform's resource group; for a scope that contains it, grant a custom reader role without log-query, shared-key, and run-history read actions in place of built-in `Reader`
  - Live part held 2026-11-24 on the hardened run (read-scope attacks with the third sample workspace: 13 held).
  - Offline part done 2026-11-22 (refusal, custom role without log, key and run-history reads, tests). Left: the conformance attack, with a workspace whose read scope is the platform subscription, on a real deployment (T190).
  - Done when: tftests cover the refusal and the role; a conformance attack in which a plan identity with a subscription-wide read scope queries both Log Analytics workspaces is recorded as held on a real deployment; the decision is in `docs/decisions.md`.
- [x] T144 (W5, W8, W10) ⚡ Runner output scope: record in `docs/decisions.md`, `docs/security-model.md` and `docs/deploy-production.md` that a workspace's runner can create output under any run of its own workspace, that this is accepted for this platform's cost target, and that an enterprise deployment closes it with per-run credentials (a short-lived credential scoped to one run's prefix, issued at dispatch); add a conformance attack that tries to change an existing output object through an append blob on Azure
  - Audit 2026-11-25: the output scope and the per-run credential design were only in `docs/decisions.md`; added to `docs/security-model.md` and `docs/deploy-production.md` on the documentation branch.
  - Append-blob attack held again on the hardened run of 2026-11-24 (10 held).
  - Docs and the append-blob attack's suite code done 2026-11-22. The attack may be violated on its first live run: Azure documents Append Block under the action the runner's create-only role holds; if so, narrow the role.
  - Done when: the docs describe the per-run credential design and what it needs on each host; the append-blob attack is recorded as held, or the role is narrowed until it is.
- [x] T145 (W5, W6) Assert the hardening settings in the Terraform tests: shared keys off, no public blob access, TLS 1.2, RBAC vaults, assignment required, API replica bound, public access prevention, audit configuration, no auto subnets, secret access scope
  - GCP live leftovers 2026-11-24: proxy hop check and destroy with protection on then off done; the storage opt-in and the new-project check are not testable with this project.
  - Azure side of T139, T128, T136, T172 and T152 done offline 2026-11-22 as well.
  - GCP side of T145, T146, T139, T128, T136, T172 and T152 done offline 2026-11-22 (each new assertion was shown to fail when its setting is flipped). Left for a real GCP deployment: the proxy hop check, the storage restriction opt-in, destroy with audit protection on then off, and the new-project API check.
  - Done when: flipping any one of them fails `make tf-test`.
- [x] T146 (W5, W6) Tag or label every resource that can carry one, and reword FR-056 to "every resource that can be tagged"
  - Done when: a tftest per module asserts the tag on each taggable resource type, and the untaggable types are listed in the module README.
- [x] T147 (W0, W2) Runner image supply chain: the Dockerfile verifies each download against the checksum in `versions.env`, mirrored providers are pinned by hash, and CI builds both images and runs `images/runner/smoke.sh`
  - Done when: changing one checksum in `versions.env` fails the build; CI has an image job. The CI job itself can only be shown running after the first push (T181).
- [x] T148 (W0) Run `TestUntrustedToolsNeverRunAsRoot` in CI in a root container
  - Done when: `make test-root` runs it locally in a container and the workflow calls it.
- [x] T190 (W8) ⚡ Conformance attacks for the Azure fixes, on a real deployment: a plan identity with a subscription-wide read scope is refused log queries (both workspaces, and through the environment's own scope), log keys, Logic App run history and another workspace's job executions, with a control read that succeeds; and on first use, check the proxy quota preflight's two calls, the delete locks on the audit workspace and records table (accepted by Azure, and blocking a resource group delete), the OS disk tag, and whether the environment's managed resource group refuses a tag
  - Recorded 2026-11-24: all held; the preflight's two calls worked; the managed resource group accepts a tag and already carries ours (a finding against the audit's assumption).
  - Suite code done 2026-11-22. Left: a third sample workspace on Azure whose read scope is the platform subscription (T192), then the live run.
  - Done when: each is recorded as held, or as a finding, in `docs/validation-azure.md`.
- [x] T149 (W8) Conformance report: record the GCP minimal egress exception as a documented exception with an attempt that writes to a bucket in another project; add a `skipped` outcome and use it for the three silent skip paths; correct the "one documented exception" wording
  - Rows shown on the hardened runs of both hosts on 2026-11-24. The write to a bucket in another project stays not testable (one project).
  - Suite code done 2026-11-22 (a `skipped` outcome, one row per documented egress exception on each host and profile, a write to a bucket in another project when `SPECPLAN_GCP_FOREIGN_BUCKET` is set). Left: the rows on a real run of each host.
  - Done when: harness unit tests cover the new outcome; ⚡ the next run on each host shows the rows.
- [x] T150 (W0) CI: validate `examples/sample-estate/azure`, run the real-provider generate test with a provider mirror, and state in `docs/operations.md` that the live suites are run by hand before a release, and why
  - Done when: `make tf-validate` covers every root and the generate test runs in `make test`.
- [x] T151 (W9) ⚡ Check that the Azure proxy VM installs security updates (assessment and one patch run) on the next hardened deployment
  - Done 2026-11-24. Finding: first boot purged `openssh-server`, which removed the VM agent, so the VM could not be patched; fixed (SSH stopped and masked). On the fixed VM an assessment and one install succeeded.
  - Done when: the result is in `docs/validation-azure.md`. Needs T164.
- [x] T189 (W6) The GCP API host builds a Secret Manager client and a runner identity it never uses (`internal/cloud/gcp/register.go`); build both only for the runner
  - Done when: a test shows the API host holds neither.
- [x] T152 (W5, W6, W10) Small fixes: stale comment in `deploy/gcp/hardened.tf`; the GCP API host no longer builds a secret client or runner identity; `docs` state that Azure run output stays recoverable 7 days past retention; ⚡ confirm on a new project whether the two preflight APIs are on by default, and document the manual step if not
  - Audit 2026-11-25: the new-project check is still not run; in spec.md "Accepted gaps".
  - The new-project check could not be run (no new project); listed in spec.md "Accepted gaps" 2026-11-24.
  - Done when: each is fixed or documented; the new-project check is recorded, or listed as an accepted gap if no new project is available.

### Design decisions (coordinator)

- [x] T153 Amend constitution Principle III and its hardened-profile text, FR-005 and FR-016 to list the two hardened egress exceptions (Azure service endpoints reach any storage account or vault in the region; GCP reaches every Google API, and Secret Manager and Firestore have no network control), what closes each (private endpoints; an organization with VPC Service Controls), and that the conformance report shows them
  - Audit 2026-11-25: plan.md, research.md and the adopter docs still said one or two exceptions; all now say four, as the constitution does.
  - Done when: constitution, spec, `docs/decisions.md` and `docs/security-model.md` agree, "awaiting the owner's confirmation" is gone, and the conformance suite records both as documented exceptions.
- [x] T154 Amend constitution Principle IV for the optional warm runner; state in SC-008 that opt-in features with a fixed charge are outside the idle limit and are listed with their cost; mark the Azure warm runner experimental until T157
  - Audit 2026-11-25: spec.md, plan.md and the docs still said the Azure warm runner had not run; corrected to the records of 2026-11-23 and 2026-11-24.
  - Done when: constitution, spec, plan.md and the docs agree.
  - Constitution 1.4.0 and SC-008 amended 2026-11-22 with the owner's approval. The matching wording in the docs and the conformance report's exception rows are done under T170 and T149.
- [x] T155 Record every change to a frozen file since the freeze in `specs/001-speculative-plan-platform/frozen-changes.md`: commit, file, what changed, who asked
  - Done when: every commit touching a frozen path is listed and the owner has read it.
- [x] T156 Reword every "accepted by the owner on <date>" in specs and docs to say the decision was made under the owner's delegation, and list them in one place for the owner
  - Done when: a search for "accepted on" finds only confirmed entries.
- [x] T157 (W5, W8) ⚡ Azure warm runner on a real deployment: first-line times (12 samples and spaced runs), the warm conformance attacks, a run in flight while the instance is replaced, the lost-run case of T129, and the billing basis of an idle replica
  - Reviewed 2026-11-24 against the record of 2026-11-23 and the hardened run: first-line times, the warm attacks (24 held on hardened), a run during a revision change, and the held-message case are in both validation pages; the billing basis is in "Accepted gaps".
  - Done when: results are in `docs/validation.md` and `docs/validation-azure.md`; the billing basis is recorded if Cost Management shows it within the run, else listed as an accepted gap.
- [x] T158 (W8) ⚡ 👤 Runs that need the owner or a public repository: interactive Entra sign-in and the Google OAuth-client sign-in (T168); GitHub Actions callers, the example workflow and the scheduled permission check against a real deployment (after T181); quickstart sections never run
  - Closed 2026-11-27: the owner decided not to grant `Application.Read.All` for the test run; the Azure permission check from GitHub, the example file on its own events and a drift check that succeeds from GitHub are in spec.md "Accepted gaps".
  - 2026-11-26: the GitHub Actions callers ran on both hosts (see T102), with the example workflow's commands in a temporary workflow, not the example file on its own events. The permission check ran from GitHub on GCP with no findings. On Azure its sign-in succeeded but it stopped at Microsoft Graph (403): it needs `Application.Read.All` with admin consent, which is the owner's to grant; owning the applications is not enough, and the workflow header now says so. Left 👤: grant it and run once, or accept the gap.
  - Audit 2026-11-25: the repository is on GitHub (private) and CI passes; the GitHub Actions callers, the example workflow and the scheduled permission check still need a deployment that trusts it.
  - 2026-11-24: both sign-ins done (T168). Left: the GitHub Actions callers, the example workflow and the scheduled permission check, after the first push (T181).
  - Done when: each is recorded as run, or listed in spec.md "Accepted gaps" with the reason.
- [x] T159 (W5, W7) Azure state in another subscription: a root `deploy/crosssub/azure-state` that the state subscription's owner applies, granting the workspace plan identities read access with the same conditions, and the lookup of state accounts outside the platform subscription
  - Done when: tftests cover the root and the refusals. Not testable live: the test tenant has one subscription; listed in "Accepted gaps".
- [x] T160 (W2, W5, W6) Adopter plan policy without a custom image: `plan_policy_bundle.source` may name a policy archive in platform storage with its SHA-256; the runner fetches it read-only, verifies the digest, and evaluates it
  - Custom policy archive run on Azure (2026-11-23) and on GCP hardened (2026-11-24, advisory). Finding: an archive packed with plain `tar` on macOS carries AppleDouble files the runner refuses; both hosts' instructions now use `COPYFILE_DISABLE=1`.
  - Offline part done 2026-11-22 (archive in platform storage, read of that one object per runner, digest checked before unpacking). Left: one run on each host with a custom policy.
  - Done when: tests cover a matching digest, a mismatch (run fails), and a missing archive with blocking on and off; ⚡ one run on each host with a custom policy.
- [x] T161 (W10) Record as accepted limits, with the reason and the alternative: `local_agent` on GCP is self-declared; a developer can record a drift commit; the Azure 20 and 30 minute outliers under SC-002; GCP destroy changes project-wide settings and needs two passes (reword FR-003); cost figures are computed from list prices (reword T111 and `docs/cost.md`)
  - Done when: spec, docs and `docs/decisions.md` agree on each.

### Access and quota

- [x] T162 👤 Owner requests Azure vCPU quota for the burstable family the hardened profile defaults to
  - Self-service requests for the Bpsv2, Bsv2 and Basv2 families in East US were refused on 2026-11-22; a support ticket is the remaining route.
  - Closed 2026-11-22: the owner decided not to open a support ticket. Exception: T164 and T151 run at a proxy size from a family that has quota (the size used on 2026-11-21), and the default size is listed in spec.md "Accepted gaps" as never run on a real deployment (T174).
- [x] T186 (W5, W10) Azure hardened preflight: check at plan time that the subscription has vCPU quota in the region for the family of `hardened.proxy_vm_size`, and refuse with a message that names the family, how to request it, and a size from a family with quota together with its monthly cost; say in `docs/deploy-azure.md` and `docs/cost.md` that a new subscription may have no quota for any burstable family (three self-service requests for 2 vCPUs in East US were refused on the test subscription on 2026-11-22)
  - Done when: tftests cover a family with and without quota; the docs state the fallback size and that it takes the hardened profile above the idle cost target.
- [x] T163 (W10) Reword cost claims to "computed from list prices on <date>"; read the bill of one idle week if a deployment is left up for T157
  - Done when: no document says "measured" for a figure that was computed.
- [x] T164 (W9) ⚡ Azure hardened at a proxy size with quota (owner's exception, T162): deploy test, conformance with no inconclusive attempt, quickstart, with GCP state (closes T107)
  - 2026-11-26: one full run on hardened with no inconclusive attempt (the storage network test goes through an outside proxy, `SPECPLAN_AZURE_OUTSIDE_PROXY`), and the quickstart walked on this profile. Still not run: a deploy test on the hardened profile, and the default proxy size.
  - Audit 2026-11-25: the 3 inconclusive attempts, the quickstart not walked on this profile, and no e2e deploy test on a hardened profile are in spec.md "Accepted gaps", pending the owner's confirmation.
  - Done 2026-11-24 at `Standard_D1pls_v7`. The full run had 3 inconclusive attempts (the storage network checks, run from inside the operator range); that test alone, with the operator range moved, held 4 of 4. Plans as a caller ran through the CLI; the quickstart was not walked section by section again on this profile.
  - Done when: results are in `docs/validation-azure.md`, which states the size used, its monthly cost, and that the default size has not run on a real deployment.
- [x] T165 (W6) GCP hardened: default `restrict_platform_storage` to `false` until it has run on a real deployment, since Owner alone cannot apply it
  - Done when: both the default and the reason are in the contract and `docs/decisions.md`; tftests updated.
- [x] T166 (W9) ⚡ 👤 Entra Agent ID on a real tenant, after the owner grants the nine Graph permissions with admin consent: apply with `enable_agent_id`, get a token as an agent identity, plan and drift in its workspace, be refused in another, destroy
  - Done 2026-11-24: a real agent identity token was accepted; plan and drift in its workspace, refused in another and for `generate`. The destroy needed four passes (T193).
  - Done when: results are in `docs/validation-azure.md` and T098, T099 and T100 rest on a real token.
- [x] T167 (W10) Record as accepted limits: no GCP organization or billing-account rights (three GCP exceptions and the budget stay untested), the Cloud Run job-run quota, one Container Apps environment per subscription, no fixed-address CI runner
- [x] T168 👤 Owner signs in interactively once on each host (browser and device code on Azure; a Google desktop OAuth client on GCP) during a live run
  - Done 2026-11-23 on both hosts. The Entra sign-in found that the API refused every interactive user token (a facet claim with an even value); fixed and re-run.

### Consistency (W10, coordinator)

- [x] T169 Bring plan.md, spec.md, research.md and data-model.md up to the build (requirement count, spike count, warm runner, GCP hardened egress, spec status, FR numbering, `module_source_allowlist`, `egress_destinations`, catalog versions)
  - Audit 2026-11-25: spec.md, plan.md and research.md brought up to the validation records (Agent ID, the policy archive, the warm runner, constitution 1.4.0, the file layout).
- [x] T170 Fix the contradictions inside the docs listed by the audit, and remove task IDs from the `Makefile`
  - Audit 2026-11-25: closed. The Makefile carries no task ID, and the task IDs in comments under `deploy/` and `modules/` are gone.
  - Docs half done 2026-11-22; the Makefile half is with the CI work.
- [x] T171 Versions: `versions.env` is the only pin (Go patch version, golangci-lint, the proxy VM images); align provider version floors across modules; record in `docs/decisions.md` why provider lock files are not committed
  - Audit 2026-11-25: the check missed several shapes of pin (a download URL, `go install …@v`, `ENV X_VERSION=`, a workflow `env`, an action by tag, shell and Go source); it now catches each. The proxy VM image families are in `versions.env`, and a test keeps the modules equal to them.
  - Done when: `tests/consistency` fails on a version pinned anywhere else.
- [x] T172 Record every default the audit found without a reason in `docs/decisions.md`; protect audit data from `destroy` on the hardened profile (delete protection on, no `force_destroy`), destroyable on minimal
  - Audit 2026-11-25: turning `prevent_destroy` off passed every test. Neither tool can plan a destroy in a test, so a module test and a consistency test now read the setting from the source.
  - Done 2026-11-24. Finding on the live run: a plain destroy with protection on deleted 87 of 106 resources before the protected ones refused; a `prevent_destroy` marker now refuses it at plan time (contract text updated).
  - Done when: tftests assert both profiles' settings.
- [x] T173 Put the Azure warm-runner spike's probe program under `tests/`
- [x] T174 Add "Accepted gaps" to spec.md: live applies with Terraform on GCP, OIDC for a CI deploy, issuers other than GitHub, regions other than the two tested, and every gap named by the tasks above; note that constitution amendments go through pull requests once the repository is public
  - Audit 2026-11-25: eleven gaps the tasks named, or the audit found, were missing; added, marked as recorded on this date and pending the owner's confirmation.

- [x] T192 (W5) Azure sample estate: a third workspace, behind the conformance switch, whose read scope is the platform subscription, with its own state prefix and nothing else, so the read-scope attacks have a subject
  - Done when: tftests cover it on and off, and the conformance suite finds it.
- [x] T191 Remove `module_source_allowlist` from the workspace model and the GCP workspace record, since both roots refuse it; and settle the OpenTofu floor (comments in `deploy/gcp` and the cross-cloud roots say 1.10, every `required_version` says 1.9) by testing the floor
  - Done 2026-11-22. The tested floor is 1.13 for both tools (earlier versions fail on features in use, mostly in the test files); recorded in `docs/decisions.md`.
  - Done when: the field is gone with its tests, and one floor is stated everywhere and was run once with that version.

- [x] T193 (W5, W9) Azure destroy with Agent ID on: on 2026-11-23 `destroy` deleted everything else but timed out after 30 minutes waiting for the three blueprints to report deleted, and they were still live afterwards; they had to be deleted through Graph by hand. Find why (a credential on a blueprint, the delete call, or the wait) and make `destroy` remove them
  - Done 2026-11-26: a full deployment with `enable_agent_id`, applied with Terraform, was destroyed in one pass on a real tenant (platform 33 min, estate 2.5 min), with no blueprint or agent identity left; the deploy test now fails if one survives (`SPECPLAN_E2E_AZURE_AGENT_SPONSOR`).
  - Cause found 2026-11-24: the module's retry on not-found also applied to the delete waits, so the agent identities' waits stalled until timeout and the blueprints were never reached; the destroy-time blueprint delete then made the provider's own delete fail with 404. Both removed (a `removed` block forgets the action). Shown in one pass on a real tenant on a root with the module's three objects, fresh and after an upgrade apply; the full deployment's own destroy, applied with the old code, needed four passes. An older deployment needs one apply before destroy (in `docs/deploy-azure.md`). Left: one full deploy with `enable_agent_id` destroyed in one pass.
  - Offline part done 2026-11-24: the provider deletes at a URL with the type cast before the key, which most likely does nothing; a destroy-time action now sends the documented delete first. Left: confirm on a real tenant that a deploy with Agent ID is destroyed in one pass.
  - Done when: a deploy with `enable_agent_id` is destroyed in one pass on a real tenant, or the cause is outside the platform and the manual step is in `docs/deploy-azure.md`.
- [x] T194 (W5) Azure: a second `destroy` after the state storage account is gone fails at plan time ("Invalid template interpolation value" on the state role assignment's scope in `modules/azure-workspace`), so a partly destroyed platform cannot be finished with Terraform
  - Audit 2026-11-25: the test proves the refresh-only plan; neither tool can plan a destroy in a test, and the file now says so. The destroy itself rests on the live record.
  - Shown 2026-11-24: with the estate and its state account deleted first, the platform destroy planned with no lookup error.
  - Offline part done 2026-11-24, in the workspace module and both roots that had the same expression. Left: one destroy on a real deployment after the state account is gone.
  - Done when: a tftest shows a workspace whose state account cannot be found still plans a destroy, and it is shown once on a real deployment.
- [x] T195 Resume the live runs stopped on 2026-11-23 at the owner's request: the Agent ID token test (the deployer now holds `AgentIdentityBlueprint.AddRemoveCreds.All`), the hardened run on each host (first live run of the reconciled dependency check; on GCP also the backend-state question and the audit-data destroy behaviour), and the second destroy pass for the GCP network
  - Audit 2026-11-25: the destroys of the two deployments left up on 2026-11-23, and the second pass for the GCP network, are not recorded; in spec.md "Accepted gaps".
  - GCP parts done 2026-11-24: hardened run, the gcs backend record and re-init, the dependency check in 2 rounds, the audit-data destroy behaviour found and fixed. Both accounts checked empty by the coordinator (Azure: only `NetworkWatcherRG`; GCP: only the `default` network and the deployer).
  - Azure parts done 2026-11-24 (hardened run, Agent ID token, the azurerm backend record and re-init, nothing left in the account but two soft-deleted Log Analytics workspaces kept 14 days at no charge). GCP parts: see the GCP run.
  - Settled offline 2026-11-24: a bundle COULD make OpenTofu use a backend other than the one the location rule approved (values depending on the command, the time, or a dependency's outputs). Fixed with static rules and a check of the backend OpenTofu actually initialised (runner contract step 6c). The live runs must show that real azurerm and gcs backend records pass that check, and that a re-init leaves the record unchanged.
  - Done when: each is recorded in the validation docs, and nothing is left in either account.

### Publication

- [x] T175 Remove `.claude/skills/` and the `.specify/` scripts and templates from the repository; keep `CLAUDE.md`, the constitution and `specs/`
- [x] T176 Add `SECURITY.md` (GitHub private vulnerability reporting) and `CONTRIBUTING.md`
- [x] T177 👤 Licence: owner confirms the NOTICE copyright holder; copy LICENSE, NOTICE and the bundled tools' licence texts into both images; name `git` in NOTICE
  - Audit 2026-11-25: closed. Both images carry the licence files and the smoke script checks them.
  - NOTICE done 2026-11-22 (holder, git). Left: the licence files in both images, checked by the smoke script.
  - Done when: the smoke script finds the licence files in the image.
- [x] T178 👤 Squash history to one commit before the first push, after a scan of the final tree for real identifiers; keep a private bundle of the full history outside the repository
  - Done, seen 2026-11-25: the published history is one commit by the owner and is pushed. The private bundle is as recorded on 2026-11-24.
  - 2026-11-24: the tree was scanned against the values in the local credential files, for non-placeholder GUIDs, task IDs in public docs and deployment names: nothing found. A bundle of the full history is kept outside the repository. Left to the owner: the squash and the push. Owner's decisions of 2026-11-24: the tool floor stays 1.13; the drop of an Azure job message on its fifth delivery is confirmed; the GCP warm runner defaults to the smallest size with room for a measured plan (1 vCPU, 1 GiB).
- [ ] T179 👤 After the push: the `release` environment, branch protection with Code Owner review; the permission check stays on demand
  - 2026-11-24, set while the repository is private: delete branch on merge, Dependabot alerts and security updates, actions required to be pinned by commit, the `release` environment limited to `v*` tags. Refused by GitHub until the repository is public (free plan): required reviewers on the environment, branch protection with Code Owner review, secret scanning.
- [ ] T180 👤 Publish `v0.1.0` as a pre-release once Phase 14's security tasks are done; then point the default images at it and test `image_mirror` ⚡
- [x] T181 First CI run on GitHub is green, including the image job
  - Done, seen 2026-11-25: CI on the default branch passes, the image job included.
  - 2026-11-24: every CI job's steps ran locally and pass (a formatting failure in `deploy/azure/main.tf` was fixed); every pinned action commit exists. The install script and the hosted runner are only tested by the first run on GitHub.
- [ ] T182 Delete merged worktrees and branches
  - 2026-11-27: thirteen merged worktrees were to go; nine are removed with their branches, and the pre-publication history is kept as a bundle outside the repository. Left: four agent worktrees locked by a session that is still running, and two agent worktrees whose commits were never merged (their files are all present in the current tree, by another route).

### Clean-up

- [ ] T183 ⚡ Delete Azure `NetworkWatcherRG` and the GCP `default` network
- [ ] T184 👤 When live testing is over: delete the Azure deployer secret and the GCP deployer key
- [x] T185 Save the raw conformance reports from the local working directories outside the repository, then delete the directories, the stale state file and the local images
  - Done 2026-11-27: every run's reports are in the archive directory outside the repository, with a bundle of all local branches; the working directories, their stale state files and the local images are deleted.
  - 2026-11-24: reports copied to an archive directory outside the repository. Left: delete the working directories after the last live run.

---

## Phase 15: Follow-ups from the audit of 2026-11-25

**Purpose**: a second audit checked every task above against the code, the tests and the
records. Its findings are noted under the tasks they concern ("Audit 2026-11-25"). What it
left open is here.

- [x] T196 Fix the defects the audit confirmed and add the tests it found missing (source check, runner, Plan API and CLI, both hosts' modules, the conformance and end-to-end suites, the version check, the release workflow)
  - Done 2026-11-25: `go build ./...`, `make test` with the real tools and the provider mirror, `make lint`, `make tf-validate` and `make tf-test` (1,298 runs, both tools) pass. Not committed at the time of writing.
- [x] T197 ⚡ Run on a real deployment of each host what this audit changed and could not run: the conformance suite with its stricter judging and the 241 denied fixtures, the new generate and audit-record attacks, the GCP leftover check, the onboarding and offboarding steps of both deploy tests, the three new record-store contract tests, and the GCP runner's tightened create condition (a wrong condition would stop runners writing output)
  - Done 2026-11-26 on both hosts, hardened profile: one full conformance run each with 0 violated and 0 inconclusive (Azure 450 attempts, 448 held; GCP 427 attempts, 413 held), 241 of 241 denied fixtures, the generate and audit-record attacks, both deploy tests with onboarding and offboarding (both tools on each host), the GCP leftover check, the three record-store contract tests on the real stores, and the tightened GCP create condition (applied, runners write output, three new attacks refused). Nine defects in the suite, the deploy tests and the permission check were found and fixed with offline tests; the one in the permission check was that it did not know the tightened condition. No product code changed. Records: `docs/validation-azure.md` and `docs/validation-gcp.md`, "Run of 2026-11-26".
  - Done when: each is recorded in the validation docs, and the counts of fixtures there are updated.
- [x] T198 Add a provider with a settable sensitive attribute to the test mirror, so the replacement of a sensitive attribute by a variable reference is proven with a real provider (US8 scenario 2)
  - Done 2026-11-27: the test mirror carries `hashicorp/tfcoremock` (test only: not in the runner image or the approved catalog); `TestLocalGenerateSettableSensitiveAttribute` imports a resource with sensitive attributes through the real generate path. `hashicorp/tls` and `hashicorp/local` were tried first and support no import. The test found a defect: the output secret scanner redacted the runner's own `var.` references for attributes named like a secret; fixed with a test. Not run on Linux before CI.
- [x] T199 Decide and close the remaining lost-run case: a claim that is written, reports an error, and cannot be read back
  - Done 2026-11-27: `Claimer.Claim` retries the create and the read-back while the claim's state is unknown, for up to two minutes, on every path; an unreadable claim is never treated as owned. Left: a claim unreadable for longer loses the run (in `docs/decisions.md`); `contracts/runner.md` still says "three tries" (T207).
  - Decided 2026-11-27 by the owner: retry the claim and its read-back until a deadline on every path, keeping at-most-once. In progress.
- [x] T200 Design decisions the audit raised, for the owner: run output stays readable to its requester after their assignment to that workspace is removed; `count` on a comparison of a sensitive value shows one bit of it per plan; three data-source types that may return content are not refused (`google_compute_instance_serial_port`, `google_runtimeconfig_variable`, `azurerm_automation_variable_*`); a parent-folder search with a fallback is now always refused when the file is absent
  - Done 2026-11-27: run reads re-check the requester's assignment to the run's workspace (and every 30 s on an open stream); rule `tf.sensitive_shape` refuses a `count`, or a number of dynamic blocks, that could depend on a secret, checked again over the module tree after init; eight data-source types joined `tf.data_content`; the parent-folder refusal stays. Corpus: 280 denied, 16 allowed. Not run on a deployment. The work found two more leaks: T205 and T206.
  - Decided 2026-11-27 by the owner: a run is readable only while its requester is assigned to its workspace; a sensitive value in `count` (which reveals the whole value in one plan, not one bit) is closed in the source check; the three data-source types join the refused list; the parent-folder refusal stays as it is. In progress.
  - Done when: each is decided and recorded in `docs/decisions.md`, with a rule or a test where the decision needs one.
- [x] T201 Bound the unit listing: `GET /v1/units` and the remote `list_units` tool read a whole bundle into memory with no reservation
  - Done 2026-11-27: a unit listing checks the stored manifest against the size limits before reading, streams each file, and is limited per caller (2) and by a per-instance byte budget (128 MiB, 10 s wait); refusals are 422 `bundle_validation` and 429 `rate_limit`. Left: the limits have no environment variable, and these 429s, like the older "Busy" ones, send no `Retry-After` although the contract says a 429 always does.
- [x] T202 Smaller items: a conformance attack in which one workspace's runner reads another's secret; the deploy preflight's list of rights omits queue, table and container writes, lock delete and disk actions; a way for tests to inspect a dev run's directory before it is removed; the `REGISTRY` default in the `Makefile` names the project's own registry
  - Done 2026-11-27, offline: the cross-workspace secret attack (`TestRunnerReadsOnlyItsOwnWorkspaceSecret`; its judging is tested offline, the attack has not run on a deployment); eight rights added to the Azure preflight, with a test that compares the list with what the modules create (the action names are not checked against a live listing); a test-only hook to inspect a dev run's directory, used by every e2e test to check the state copies; `REGISTRY` defaults to `localhost/specplan`.
- [x] T203 Merge the documentation branch and bring the adopter docs up to this audit's changes: 241 denied fixtures on the next run, the refusal of `data "local_command"` in `docs/security-model.md`, and the open items above in the status page
  - Done 2026-11-26: the documentation branch is merged; the adopter docs carry the 241 fixtures, the refusal of `data "local_command"`, and the results and open items of the run of 2026-11-26.
- [x] T204 👤 Owner confirms the entries recorded in spec.md "Accepted gaps" on 2026-11-25, or re-opens the tasks they close (T084, T089, T098, T103, T164, T195)
  - Done 2026-11-27: the owner confirmed the entries listed in spec.md "Accepted gaps" as they stood after the run of 2026-11-26.
  - 2026-11-26: the live run closed or narrowed several of these entries (a full conformance run on hardened, the Agent ID one-pass destroy, generate with a real provider, Terraform for the Agent ID objects); spec.md "Accepted gaps" shows what is left for the owner to confirm.
- [x] T205 A secret in error text: OpenTofu quotes a sensitive argument in a function's error message (`cidrhost`, `parseint`, `jsondecode`, ...), and each failing precondition or expression is one bit; a failed plan has no plan data, so only loaded credentials are scrubbed. Reproduced with the tool alone on 2026-11-27; documented under residual risks in `docs/security-model.md`
  - 2026-11-27, measured: one failed plan can return a whole secret, through function errors, through which of many fixed-message conditions fail, and through the progress addresses of the resources that passed; `can()` and `try()` also drop sensitivity (one bit per expression), and timing is a further channel. Proposed: full errors from a validate step with no credentials, one fixed line for any failure after state is reachable, progress held until a unit succeeds. Waiting for the owner's choice; `contracts/runner.md` would need rewording.
  - Done 2026-11-27, offline: the owner chose the two-tier design. A static check (`init -backend=false` and `validate -json`, before any credential, state or dependency output is in reach) returns its errors in full; any later failure returns one fixed line per unit (`internal/runner/failure.go`, `static.go`); plan progress is held until a unit succeeds, with phase-only liveness and a 15 s heartbeat meanwhile. The same attack with two different secrets gives byte-identical output on chunks, CLI, result JSON and MCP (`tests/e2e/failtext_test.go`). `contracts/runner.md` reworded (step 6a failure text, step 7, output rules) and logged in `frozen-changes.md`. Left as documented residual risks: `can()`/`try()` on a successful plan, denied-versus-failed as a second bit, scrubbing as a guess oracle, timing. The conformance attack has not run on a deployment; the cost of `validate` with large provider schemas is not measured.
  - Done when: the owner has chosen what a failed plan may show, it is implemented with tests that try to read the planted secret this way, and the runner contract's wording on error text agrees.
- [x] T206 A Terragrunt dependency's sensitive output reaches the unit as a plain variable; declared non-sensitive and put in an output, it is printed in clear. Reproduced with the tools alone on 2026-11-27; not yet shown through the platform, and not in the adopter docs
  - Done 2026-11-27, offline: shown through the dev harness first (every vector leaked, transformed values too), then closed. The runner denies a run unless each variable that receives a sensitive dependency output is declared `sensitive` (rule `tg.sensitive_input`, checked before and after the plan); rule `tg.dependency_outputs` refuses dependency outputs in any Terragrunt setting but an `inputs` value; the values join the scrub set and Terragrunt's error text is withheld for such a unit. Corpus: 292 denied, 18 allowed. The conformance attack has not run on a deployment.
  - Done when: an end-to-end test shows whether the platform leaks it, it is closed (the runner scrubs or refuses such values) with a test and a conformance attack, and the docs say what is guaranteed.
- [x] T207 👤 `contracts/runner.md` (frozen) says the claim is tried "up to three tries" in two places; since T199 it is retried for up to two minutes
  - Done 2026-11-27: the owner asked for the change; both places now say the claim is retried for up to two minutes, logged in `frozen-changes.md`.
- [x] T208 👤 spec.md US1 scenario 1 says progress with "phase and resource addresses" starts streaming; since T205 addresses arrive only when a unit's plan has succeeded (phases and a heartbeat stream meanwhile). The owner decides the wording
  - Done 2026-11-27: the owner chose to keep holding and asked for the wording; US1 scenario 1 now says phases and a heartbeat stream at once, and addresses and counts follow only when a unit's plan has succeeded.
- [x] T209 `terraform_data` with `ignore_changes = [input]` plans its `output` from state without the sensitive mark; only the exact-value scrubber hides it (found during T205)
  - Done 2026-11-27, offline: wider than first seen. `ignore_changes` makes no difference: nothing a provider computes is marked, so `terraform_data.output`, `null_data_source` outputs and `time_static` attributes gave an unmarked copy of a state secret or a loaded credential, and a transform (`upper`, `substr`) got it past the scrubber on every surface. Closed for those three by rule `tf.unmarked_copy` (not allowlistable; submitted, generated and downloaded code), and the summary gives a `terraform_data` output its input's mask. Corpus: 296 denied, 19 allowed. Residual, in `docs/security-model.md`: values other providers compute from a sensitive argument (`random_shuffle`, `random_id`, `random_pet`, `time_offset`, `time_rotating`, any other provider) are hidden only by exact-value scrubbing. The conformance attack has not run on a deployment.
  - Done when: it is reproduced through the platform, and either closed with a test or recorded as a residual risk in `docs/security-model.md`.

---

## Dependencies & Execution Order

### Phase Dependencies

- **Setup (1)** → **Foundational (2)** → everything else.
- **US2 (3)** core needs only Phase 2.
- **US1 (4)** needs the images from US2 (T034, T035). Its spikes (T040–T043) can start right
  after Phase 2.
- **US3 (5)** needs US1 on at least one host.
- **US4** needs US1 on both hosts. **US5, US6** need US1. **US7, US8, US9** need US2 and US1.
  **US10** needs US1 and US3.
- **Polish (13)** last; docs can start as soon as the behaviour they describe is stable.

### User Story Dependencies

```text
Setup → Foundational → US2 core ─┬→ US1 Azure ─┬→ US3 → US10
                                 └→ US1 GCP  ──┤
                                               ├→ US4 (needs both hosts)
                                               ├→ US5, US6
                                               └→ US7, US8, US9
```

### Parallel Opportunities

After Phase 2, these sessions can run at the same time without touching the same files:

| Session | Tasks |
|---|---|
| W1 source check | T014, T018–T020 |
| W2 runner | T015, T017, T027–T034 (needs T018–T020 for T028) |
| W3 API | T016, T021–T026, T035, T118 |
| W4 CLI | T036–T038 (needs T018–T020 for T037) |
| W5 Azure host | T040, T042, T044–T047, T116 |
| W6 GCP host | T041, T043, T050–T053 |

Later: W7 (T068–T073) once both hosts deploy; W8 conformance (T058–T067) once one host
deploys; W9 (T098–T099, T103–T106) after US1.

---

## Implementation Strategy

### MVP (Phases 1–5)

1. Setup and Foundational.
2. US2 core against fakes, in parallel with the US1 spikes on real accounts.
3. US1 on Azure, then GCP (or in parallel sessions).
4. US3 conformance. **Stop and validate**: deploy, plan, and proof on both hosts.

### Incremental delivery

P2 stories next (US4, US5, US6), then P3 (US7, US8, US9, US10). Each story ends with its own
end-to-end test and can be demonstrated alone.

### Real accounts

Tasks marked ⚡ and every end-to-end and conformance task need the owner's Azure subscription
and GCP project. Everything else runs locally.

---

## Notes

- A spike that fails changes the design: update research.md and the affected contract before
  continuing, not after.
- Contract changes after Phase 2 go through the spec.
- Commit after each task or logical group; keep each workstream on its own branch.

# Phase 0 Research: Speculative Plan Platform

Date: 2026-11-17; statuses brought up to the build on 2026-11-22 and to the validation records on 2026-11-25. Sources: four research passes against current vendor docs, pricing data, the
OpenTofu v1.13.9 source, and local experiments with tofu 1.13.9, terragrunt 1.2.2, conftest
0.71.1, and gitleaks 8.30.1. "VL" = verified by local experiment. "Spike" = not yet verified
against a real cloud account; listed again under [Spikes](#spikes).

Prices are list prices, mostly East US / us-central1, and are estimates.

## Core design

### R1. Static source check is a purpose-built Go checker, not conftest on raw HCL

- **Decision**: a Go checker built on `hashicorp/hcl/v2` (`hclsyntax` and `hcl/json`) that
  walks every block and every function-call expression against **allowlists**, and fails
  closed on parse errors, unknown file types, and unknown constructs. conftest/OPA is kept for
  the adopter's plan policy on plan JSON.
- **Rationale** (VL): `conftest --parser hcl2` turns expressions into strings, so policies
  regex-match text; `dynamic` blocks hide block types; `.tf.json` fails or parses with a
  different shape. HCL function names can't be computed, so an AST walk is complete.
- **Alternatives**: conftest on raw HCL (evadable); denylist in Go (misses new language
  features).

### R2. What the source check must cover

- **Decision**: allowlist block types, functions, resource/data types, provider and module
  sources. Deny at minimum:
  - Terragrunt: `run_cmd`, all hooks, `extra_arguments` (incl. `env_vars`, `-backend-config`),
    `sops_decrypt_file`, `get_env` outside an allowlist, `read_terragrunt_config` /
    `read_tfvars_file` / `file` outside the bundle, `generate` writing outside the unit,
    remote `include` and `terraform.source` outside the allowlist, `engine`,
    `terraform_binary`, `download_dir`, `iam_role` and auth-provider commands, `errors` retry
    blocks, stacks with non-allowlisted sources, cross-workspace `dependency` without
    `mock_outputs` allowed for `plan`.
  - OpenTofu: `data "external"`, `data "http"` outside an allowlist, `terraform_remote_state`,
    `nonsensitive()`, file functions with absolute paths or `..`, provider arguments that set
    credentials, identities, or endpoints, `encryption` blocks (an external key provider runs a
    command at init and plan, VL), unapproved providers and module sources, non-literal backend
    attributes (early evaluation lets variables feed the backend, VL), provisioners.
  - Files: `*_override.tf`/`.tofu`/`.json` and `override.*` files, a `.tofu` file shadowing a
    `.tf` file, `.terraform/`, `.terragrunt-cache/`, project-local CLI config files,
    `.gitleaks.toml`, symlinks. `*.auto.tfvars` are allowed but parsed.
- **Rationale**: each item either executes code, reads outside the bundle, reaches the network,
  redirects credentials, or defeats masking. Items marked VL were reproduced locally.

### R3. `terragrunt render` runs only after the source check passes

- **Decision**: order is source check → `terragrunt render --format json
  --no-dependency-outputs` → state-location extraction → location rule. Render stderr is
  scanned for errors because its exit code is unreliable (VL).
- **Rationale** (VL): render executes `run_cmd`, evaluates `get_env` and `sops_decrypt_file`,
  and by default resolves `dependency` outputs from remote state. It is not a safe first step.

### R4. State-location extraction

- **Decision**: one Go extractor. For Terragrunt units: take `remote_state.backend` and
  `remote_state.config` from the rendered JSON if present; otherwise HCL-parse each
  `generate.*.contents` string for a `terraform { backend }` block. For plain roots: HCL-parse
  the unit's `.tf`/`.tofu`/`.tf.json` files. Backend attributes must be literals after
  rendering. Result: `azurerm` → account, container, key; `gcs` → bucket, prefix.
- **Rationale** (VL): `remote_state` renders fully resolved; `generate` renders only as file
  text; a plain `backend` block is invisible to render.

### R5. Routing: the caller names the workspace, the runner enforces it

- **Decision**: no separate resolve job. The CLI runs the same source check and extraction
  locally, asks the API which workspace owns that state location, and submits the run for that
  workspace. The API authorizes the caller for it. The runner, which can only read that
  workspace's state, repeats the source check and extraction and denies the run unless the
  real location is registered to its workspace. Callers without Terragrunt installed, or
  calling the API directly, pass the workspace explicitly.
- **Rationale**: a wrong or forged workspace is harmless: the caller must be authorized for it,
  and its runner can read nothing else. Dropping the resolve job removes a cold start from
  every plan and a whole component from the custom surface. Local checking also gives instant
  feedback.
- **Alternatives**: an isolated resolve job with no identity and no network (the original
  design). Costs a second cold start per plan, and "no network" can't be enforced at zero cost
  on the Azure minimal profile.
- **Constitution**: decided under the owner's delegation (see
  [docs/decisions.md](../../docs/decisions.md#how-these-decisions-were-made)); Principle III was
  revised in version 1.1.0 (the constitution is now at 1.3.0).

### R6. Output: never stream raw tool output

- **Decision**: the runner buffers tool output. While running, it emits progress events built
  from OpenTofu's machine-readable event stream (phase, resource address, counts; no values).
  After the plan completes, it builds the plan text and the structured summary from
  `tofu show -json` using the sensitivity masks, redacts, and emits them.
- **Rationale** (VL): human plan output prints `nonsensitive()` results, outputs, `file()`
  contents, and import IDs in cleartext; `show -json` has every sensitive value in cleartext
  beside its mask; provider errors can contain secrets.
- **Spec impact**: US2 scenario 1 now promises progress within seconds and the plan body at
  completion.

### R7. Redaction layers

- **Decision**: (1) structural: values under a sensitivity mask or a provider-schema-sensitive
  attribute are never emitted; (2) exact-value scrubbing, in our code, of every secret the
  runner loaded and every state value under a sensitivity mask, plus base64, hex, and
  URL-encoded forms; (3) gitleaks binary as a secondary net, run with a platform config, cwd
  outside the bundle, and `--ignore-gitleaks-allow`.
- **Rationale** (VL): gitleaks missed a generic `client_secret`, and a `.gitleaks.toml` in the
  bundle suppressed all findings. `--redact` masks its report, not the stream.
- **Residual risk**: arbitrary transformations (hashing, reversing) defeat scrubbing. This is
  the accepted insider risk already recorded in the spec.

### R8. Units with no state

- **Decision**: the runner checks whether the state object exists. If not, it plans a rewritten
  working copy whose backend is local and in-memory for the run. Override files are denied by
  the source check, so submitted code can't out-rank the rewrite.
- **Rationale** (source, v1.13.9): both backends' `StateMgr` take a lock and write an empty
  state when none exists, regardless of `-lock=false`. A read-only identity fails there.
- **Confirmed** (spikes T042, T043): on both clouds `tofu init` itself fails with 403 when the
  state object is missing, before `plan` runs. The runner checks existence before `init`.
  With locking left on, a read-only plan on GCS hangs at "Acquiring state lock", so every
  backend-touching command passes `-lock=false` and the runner enforces its own time limit.

### R9. Provider and module lockdown

- **Decision**: providers come only from a read-only filesystem mirror baked into the runner
  image, via a platform `TF_CLI_CONFIG_FILE` with `direct { exclude = ["*/*/*"] }`. The runner
  fixes `HOME` and strips `TF_CLI_ARGS*`, `TF_PLUGIN_CACHE_DIR`, and `TG_*`. Module sources are
  restricted by the source check to in-bundle paths plus an admin allowlist of hosts, and (where
  the profile has one) by the egress allowlist.
- **Rationale** (VL): an unmirrored provider fails init; project-local CLI config is ignored;
  a mismatched lock hash fails init. OpenTofu has no module mirror mechanism.

### R10. Multi-unit runs

- **Decision** (revised after implementation): the runner plans each unit in turn, not with
  `terragrunt run --all`. Each unit gets its own event stream, plan file, exit code, and
  no-state handling, which `run --all` can't give per unit. Run exit code: 1 if any unit
  fails, else 2 if any has changes, else 0. Each unit's exit code travels in its final
  `progress` chunk (`phase: done`). Units run in dependency-free order. Dependency outputs
  are read from real state, without a lock, only when every dependency target in the bundle
  is in the run's workspace and has state (FR-043); otherwise every dependency needs mock
  outputs, and a dependency on another workspace without them is denied.
- **Cost**: no parallelism across units within a run. Revisit if large `--all` runs are slow.

### R11. Import/generate

- **Decision**: supported for developers and local agents. Generated files are post-processed:
  comments stripped, then redaction applied.
- **Rationale** (VL): the generated file omitted sensitive computed attributes but its header
  comment carried the import ID.
- **Confirmed** (spike 9, docs/spikes/generate-config.md, local): OpenTofu writes `null` for
  write-only attributes, most of which are not marked sensitive; the runner turns sensitive
  and write-only attributes into variable references. On real deployments generate has run
  with the built-in `terraform_data` only, not with `azurerm` or `google` resources.

### R12. Identity model: trusted OIDC issuers plus the platform's own assignments

- **Decision**: the API validates bearer tokens itself against a configured list of trusted
  issuers and audiences, maps each to a principal string, and authorizes from an assignment
  table (principal → workspace → operations, with caller type). Assignments are declared in
  Terraform. No cloud gateway and no directory role claims are needed.
  - Developers: Entra (Azure host) or Google (GCP host).
  - Local agents: same user. Azure host: a second public client app, so the token identifies
    the agent client. GCP host: self-declared caller type. Either way it is a governance
    marker, not a boundary.
  - Cloud agents: the API trusts GitHub's OIDC issuer directly, matched on repository ID and
    owner ID (and both the legacy and immutable subject formats).
  - Service callers: managed identity (Entra) or service account (Google) tokens.
- **Rationale**: one model for both hosts; needs no Entra write beyond one app registration;
  group claims would need paid Entra tiers; validating GitHub tokens in the API needs no
  per-cloud federation.
- **Alternatives**: Entra app roles and a `roles` claim (Azure-only, assigning roles needs
  more directory rights); Cloud Run IAM invoker as the gate (blocks non-Google tokens).

### R13. Entra Agent ID is a switch in the Azure root

- **Decision**: `enable_agent_id` in `deploy/azure`, off by default. When on, the same apply
  creates one blueprint and one agent identity per workspace, each with a sponsor. The API
  accepts agent-identity tokens through R12 (Entra issuer, `azp` = agent identity).
- **Rationale**: it needs directory roles (Agent ID Developer/Administrator), and some
  governance features need extra licensing, so it can't be on by default without breaking
  "subscription-level rights only". As a switch it stays in the single apply for adopters who
  have the role.
- **Spike**: no Terraform resource was found; it is provisioned through Microsoft Graph. Find
  a way to make those calls from Terraform that works with both tools, or fall back to a
  documented script invoked by the module.
- **Status** (spike 11, docs/spikes/agent-id.md): built in `modules/azure-agent-id` with the
  `msgraph` provider. In the spike of 2026-11-21 the test tenant's deployer was refused
  every Agent ID call, and the provider was shown with both tools on ordinary Graph types
  only. Since then (docs/validation-azure.md): on 2026-11-23, with the nine Agent ID
  permissions granted, an apply with OpenTofu created a blueprint, blueprint principal and
  agent identity per workspace on a real tenant, each with a Microsoft 365 group as sponsor;
  on 2026-11-24, with `AgentIdentityBlueprint.AddRemoveCreds.All` also granted, a token
  issued to an agent identity was accepted by the Plan API as a cloud agent (plan and drift
  in its workspace; another workspace and `generate` refused; audited). Still unproven:
  the same with Terraform, a user as the deployer, and a full deployment with Agent ID on
  destroyed in one pass (it took four; the fix was shown in one pass on a root with the
  module's three objects).

### R14. GCP developer sign-in

- **Decision**: default is Google identity tokens from `gcloud auth print-identity-token`,
  verified by the API (zero console steps). Optional: the adopter creates one OAuth consent
  screen and Desktop client in the console and passes its ID as a variable; the CLI then does
  a loopback PKCE login and tokens are bound to that client.
- **Rationale**: Google's API for creating OAuth clients was shut down in March 2026, and the
  newer resources need an organization. Google describes the gcloud user token as
  development-grade because its audience isn't service-specific.
- **Decided** on 2026-11-17 under the owner's delegation
  ([docs/decisions.md](../../docs/decisions.md#how-these-decisions-were-made)). The docs must
  state the difference.

### R15. MCP

- **Decision**: official Go SDK `github.com/modelcontextprotocol/go-sdk` pinned at v1.8.0.
  Local server over stdio inside the `iac` binary; remote tools served by the Plan API over
  streamable HTTP behind the same bearer validation.

## Azure host

### R16. Compute and dispatch

- **Decision**: Container Apps, Consumption. Plan API as a scale-to-zero app. One event-driven
  job per workspace on a Storage Queue (`queueLength=1`, `minExecutions=0`), scaler
  authenticated by managed identity, `replicaRetryLimit=0`.
- **Facts**: no charge when nothing runs; monthly free grant of 180,000 vCPU-s and 360,000
  GiB-s. Storage Queue polling costs about 0.04 USD per queue per month; Service Bus Standard
  has a 10 USD base fee. Scaler polling adds up to 30 s to start (configurable).
- **Confirmed** (spike T040): `azurerm_container_app_job` sets the scale-rule identity
  directly; azapi isn't needed. The scaler identity needs Storage Queue Data Reader as well as
  Storage Queue Data Message Processor; with the second alone it gets 403 and never starts a
  run. One execution per message, no retries. Measured: a container started about 54 s after
  its message. Polling costs about 0.07 USD per workspace per month, computed from list prices
  on 2026-11-19 for the measured number of calls.
- **Constraint found**: a subscription may allow only one Container Apps environment;
  creating one took 3–17 min and deleting one 22–24 min. Preflight warns when one exists.
- **Run ID delivery**: the runner claims its message from the workspace queue at start
  (`azure.ClaimRun`), deleting it before use so a run executes at most once. With the warm
  runner on, every runner of the workspace also creates the run's claim object before
  executing it, and the warm instance deletes its message only after that claim.

### R17. State, records, output

- **Decision**: Table Storage for the registry, assignments, runs, and audit. Blob Storage for
  bundles and run output. Output is numbered chunk blobs per run, which gives resumable
  streaming by chunk index and is the same shape on both hosts.
- **Alternatives**: append blobs (Azure-only shape; 50,000-append cap).

### R18. Per-workspace state scoping

- **Decision**: Storage Blob Data Reader on the workspace's container, or with an ABAC
  condition (`condition_version = "2.0"`) on container name and blob path prefix for shared
  containers.
- **Facts**: leasing a blob requires `blobs/write`; Reader has only `blobs/read`.
- **Confirmed and corrected** (spike T042): a path-only condition breaks `tofu init`, because
  listing blobs carries no blob path. The condition also allows list requests whose requested
  prefix starts with the location's prefix.
- **Provider sign-in** (spike T042): the `azurerm` provider can't use a managed identity on
  Container Apps (it speaks only the VM metadata protocol); the backend can. The Azure host
  serves the identity's tokens to the provider from a loopback endpoint for the length of
  the run.

### R19. Hardened profile on Azure

- **Decision**: custom VNet with a workload-profiles environment (Consumption profile only);
  NSG outbound deny with service-tag allows; route egress through a small proxy VM that
  allowlists by server name; service endpoints plus Storage and Key Vault firewalls limited to
  the environment subnet; per-caller rate limits in the API.
- **Facts**: a custom-VNet environment has a fixed cost of about 22–26 USD a month (load
  balancer and public IP). Excluded because each breaks the 50 USD cap: API Management
  Developer (about 48), Azure Firewall Basic (about 288), NAT Gateway (about 33), three private
  endpoints (about 23).
- **Estimated idle cost**: minimal 0–6 USD; hardened 23–42 USD. Hardened on Azure can't reach
  zero.
- **Spike**: service endpoints on the delegated subnet; proxy VM design and price.
- **Confirmed** (spike 7, docs/spikes/azure-hardened.md, and the conformance suite on a
  hardened deployment, docs/validation-azure.md): service endpoints work on the delegated
  subnet, and the proxy VM held every egress attack. Idle about 29.80 USD a month with the
  default `Standard_B2pts_v2`, computed from list prices on 2026-11-21 for the resources the
  deployment held; the test subscription had no quota for that size, so
  the run used `Standard_D1pls_v7` (about 55 USD a month).

### R20. Egress on the Azure minimal profile

- **Decision**: no network egress allowlist on Azure minimal. Controls there are the source
  check, mirror-only providers, and the module source allowlist.
- **Rationale**: any egress control needs the custom VNet (about 22 USD a month idle), and a
  sidecar proxy isn't a boundary because containers in a job share a network namespace.
- **Constitution**: decided under the owner's delegation, and recorded as a documented
  exception in Principle III (version 1.1.0; since version 1.3.0 beside the GCP minimal
  profile's; since version 1.4.0 one of four, two on the minimal profiles and two on the
  hardened ones).

## GCP host

### R21. Compute and dispatch

- **Decision**: Cloud Run service for the API (scale to zero, 60-minute request cap, clients
  reconnect). One Cloud Run job per workspace; the API starts executions directly with
  per-execution overrides, using `roles/run.jobsExecutorWithOverrides` granted per job.
- **Facts**: jobs free tier 240,000 vCPU-s and 450,000 GiB-s a month.
- **Spike**: per-job grant of that role; `maxRetries = 0`.
- **Confirmed** (spike 5, docs/spikes/gcp-job-exec.md): the role granted on one job lets the
  dispatcher start that job with overrides and no other; an execution is not retried.
- **Warm runner** (optional, per workspace): a Cloud Run worker pool instance of the runner
  image takes offers from a Pub/Sub subscription; the API still starts the job for every run,
  and whichever runner creates the run's claim object first executes it.

### R22. State, records, output

- **Decision**: Firestore (free tier) for registry, assignments, runs, audit. GCS for bundles
  and numbered output chunks. Workspace state scoping by managed folder with
  `roles/storage.objectViewer` (no `storage.objects.create`, so no lock object).

### R23. Egress and hardened profile on GCP

- **Decision**: Direct VPC egress with all traffic through the VPC on **both** profiles (no
  fixed cost). Minimal: a private DNS zone maps `*.googleapis.com` to
  `private.googleapis.com` (199.36.153.8/30), and firewall rules allow TCP 443 to that range
  and deny everything else; there is no Cloud NAT, so runners reach Google APIs and nothing
  else. Hardened: Cloud NGFW Standard rules with FQDN objects (per-GB charge only), Cloud NAT
  only when a workspace needs non-Google destinations.
- **Facts**: VPC Service Controls needs an organization, so "private-only" on GCP means a
  private path plus IAM, not a perimeter. Secure Web Proxy is about 912 USD a month. The
  firewall works on address ranges, so it cannot tell the platform's projects from other
  projects' Google APIs (recorded in docs/decisions.md).
- **Built** (minimal): as above, in `modules/gcp-platform`. `catalog.egress_destinations` is
  refused on the minimal profile. The conformance suite found `example.com` and `1.1.1.1`
  unreachable and Cloud Storage reachable from a job with the runner's network
  (docs/validation-gcp.md).
- **Changed after the spike** (hardened): FQDN objects program addresses, not names (an
  allowlisted address under another server name, or none, got through), and need Cloud NAT;
  the hardened profile is instead an SNI proxy on an e2-micro VM reached through a tagged
  route (`modules/gcp-hardened`), with bucket IP filtering for platform storage behind
  `hardened.restrict_platform_storage`. See docs/spikes/gcp-hardened.md.
- **Status**: built; the conformance suite held on a hardened deployment, which also planned
  Azure state through the proxy's names (docs/validation-gcp.md). Bucket IP filtering has not
  run on a real deployment: it needs `roles/storage.admin` besides Owner.
- **Idle cost, computed from list prices on 2026-11-21** for what a real deployment kept at
  idle: minimal about 0.20 USD a month, the private DNS zone; hardened about 10.4 USD a month
  (about 0.25 USD within Compute Engine's free tier).

### R24. Images

- **Decision**: published, signed public images on GHCR, made by the release workflow (scan,
  provenance attestation, keyless signature, then the version tag). Build-from-source pushes to
  the adopter's own registry.
- **Correction**: only Azure can pull public GHCR images directly. Cloud Run pulls from
  Artifact Registry, Container Registry, and Docker Hub only, so on GCP release images run
  through `image_mirror` (an Artifact Registry remote repository for `ghcr.io`, same digest,
  no fixed charge) or a copy in Artifact Registry. On Azure `image_mirror` is an optional
  cache (ACR Basic, about 5.07 USD a month). See docs/releases.md.
- **Status**: `v0.1.0` is published as a pre-release (2026-12-08); the mirror is validated offline only.

## Cross-cloud

### R25. Azure host reading GCP

- **Decision**: a project-level workload identity pool and OIDC provider trusting the Entra
  tenant; `google.subject` mapped from `sub` (the managed identity's object ID); each
  workspace's read-only service account grants `roles/iam.workloadIdentityUser` to exactly one
  subject. The audience is one Entra app registration with an Application ID URI. The runner
  entrypoint writes a URL-sourced `external_account` credential file at start (the identity
  header is a per-container value) and sets `GOOGLE_APPLICATION_CREDENTIALS`.
- **Facts**: the Go auth library used by the `gcs` backend and `google` provider supports this
  with service account impersonation. Tokens last an hour and refresh.
- **Spike**: issuer string and trailing slash; the app-registration-free audience.
- **Confirmed** (spike 2, docs/spikes/azure-to-gcp.md): the v1 issuer with its trailing slash;
  the audience is an application of the deployment with assignment required, not the
  registration-free `api://AzureADTokenExchange`, which Entra issues to any identity in the
  tenant. The credential file points at a loopback endpoint the runner serves, not at the
  container's identity endpoint. On 2026-11-22 an Azure-hosted deployment planned a workspace
  with an `azurerm` and a `gcs` location in one request through the API and a runner job.

### R26. GCP host reading Azure

- **Decision**: a user-assigned managed identity per workspace in the adopter's subscription
  with a federated credential trusting `https://accounts.google.com`, subject = the workspace
  service account's unique ID, audience `api://AzureADTokenExchange`. The entrypoint fetches a
  Google ID token from the metadata server, writes it to a file, and sets the `ARM_*` OIDC
  variables with `use_azuread_auth`.
- **Facts**: 20 federated credentials per identity. The azurerm provider reads the token file
  once, so the entrypoint writes a fresh token immediately before the run; one hour covers the
  run time limit.
- **Status**: built (`deploy/crosscloud/gcp-host-azure-state`, `azure_state` in `deploy/gcp`).
  It needs the hardened profile, whose proxy allows the Entra, Resource Manager, and state
  account names; a hardened deployment planned the mixed sample estate end to end on real
  accounts and passed `TestCrossCloudLive` (docs/spikes/gcp-to-azure.md,
  docs/validation-gcp.md).

### R27. Read-only roles for refresh

- **Decision**: Azure: `Reader` plus a custom "plan reader" role whose extra actions are an
  explicit, per-workspace, admin-chosen list (default empty). GCP (revised after spike
  T043): a custom per-workspace "plan reader" role holding an explicit list of control-plane
  read permissions, created in each read-scope project, extended through
  `extra_read_actions`. Revised again: `extra_read_actions` is an allowlist, one rule shared by
  the roots and the permission drift check (`modules/read-actions/rules.json`). Azure accepts
  only control-plane actions ending in `/read`, and no list action at all, so key-listing
  actions can't be opted into. GCP accepts only the verbs `get`, `list`, and `getIamPolicy`,
  outside refused prefixes (objects, Firestore, Cloud Run executions, log entries, secrets,
  services whose `get` returns keys). Everything else is refused at plan time.
- **Why not `roles/viewer`** (spike T043): it includes Firestore document reads, and every
  bucket grants object read to `projectViewer:<project>` by default, so a plan identity read
  the record store and another workspace's state. `roles/iam.securityReviewer` lists every
  object name in every bucket. Adopters should remove `projectViewer` object access from
  their own state buckets; the conformance suite checks the platform's buckets for it.
- **Rationale**: `Reader` fails refresh for resources that list keys (Cosmos DB, Redis, App
  Service settings). Those actions return real secrets, and a storage key can write state, so
  they are not offered: such resources can't be refreshed by a plan identity. (An earlier
  decision let an admin enable one per workspace.)

## Security and management review (2026-11-17)

A review of the design against Azure and Google Cloud security and management practice, done
from knowledge of the vendors' well-architected guidance and security benchmarks, not a fresh
read of current docs. Items marked Spike need confirming.

### R28. Runners have no record-store access

- **Decision**: only the API reads and writes records. A runner gets its input from
  `request.json` in its run prefix and reports through its final `status` chunk.
- **Rationale**: Table Storage and Firestore grant access per table or per database, not per
  row. A runner that could update its own run could rewrite other workspaces' runs, the
  assignments, or the registry.

### R29. Per-run bundle copies under a workspace prefix

- **Decision**: deduplicated uploads live under `content/` and are API-only. The API writes
  each run's bundle to `ws/<workspace>/runs/<id>/`. Runner blob access is scoped to
  `ws/<workspace>/` (ABAC prefix condition on Azure, managed folder on GCP) and is
  create-only for output. On GCP the read role is on the
  `ws/<workspace>/` managed folder and create is a bucket-level grant with a condition that
  admits only `ws/<workspace>/runs/<one segment>/out/`.
- **Rationale**: a shared content store let any runner read another team's code.

### R30. Audit and access logging

- **Decision**: audit events go to the record store and to the host's logging service. Turn
  on access logging for platform storage and secrets, and for sample-estate state storage
  (Azure diagnostic settings; GCP Data Access audit logs). Docs tell adopters to do the same
  on their own state storage.
- **Rationale**: the API identity can overwrite its own record store, and without access logs
  there is no evidence for "callers never read state".
- **Cost**: within free allowances at expected volume. On Azure a daily ingestion cap bounds
  it; a GCP project can't set one, so the API's request logs are kept out of the default
  bucket instead (FR-056, accepted exception 4).

### R31. Identity hardening

- **Decision**: require assignment on the sign-in app; restrict the Azure-to-GCP audience app
  to runner identities with an app role; device-code sign-in off by default; no keys or client
  secrets on any platform identity, checked by the permission check.
- **Spike**: whether the deployer's `Application.ReadWrite.OwnedBy` permission is enough to
  assign an app role on an application it owns.
- **Confirmed** (spike 2, and `deploy/crosscloud/azure-host-gcp-state` applied on 2026-11-21
  and 2026-11-22): it is; the deployer created the audience application, required assignment,
  and assigned the `runner` role to the workspace's managed identity.

### R32. Storage, secrets, and supply chain

- **Decision**: identity-only access to platform storage, no public access, TLS 1.2 or later,
  lifecycle-enforced retention; Key Vault with role-based access and purge protection on
  hardened; Terraform never sets secret values. Images by digest; Actions pinned to commit
  hashes; vulnerability scanning in CI; build provenance on releases; optional registry mirror.
- **Built**: the roots refuse images by tag; every action in `.github/workflows` is pinned to
  a commit that matches its release tag; CI runs `govulncheck` on the Go dependencies; the
  release workflow scans each image with Trivy (critical findings stop the release), attests
  build provenance for images and CLI binaries, and signs the images with cosign before it
  tags them; base images and the Go toolchain image are pinned by digest in `versions.env`;
  `image_mirror` exists on both hosts (validated offline only). On GCP, Cloud Storage still
  accepts HMAC-signed requests, which only an organization policy can refuse (a documented
  exception; docs/decisions.md).

### R33. Exposure, cost, and operations

- **Decision**: the API stays public with in-app authentication, bounded by a maximum instance
  count and request size limits, with authentication before any expensive work. Custom network
  on GCP, never the default one, with denied egress visible in the subnets' VPC Flow Logs
  (firewall rules logging does not support Direct VPC egress). The Azure hardened proxy VM has no
  public IP, no SSH, and automatic patching. Tags on everything that can carry them, a
  subscription budget and a log ingestion cap where the host allows them (Azure), a documented
  remote backend, and a recommendation to run the platform in its
  own subscription or project with workload owners granting read access.
- **Spike**: whether an IP allowlist on Container Apps ingress is free.
- **Confirmed** (spike 13, docs/spikes/azure-identity-ingress.md): ingress IP restrictions
  have no meter; `api_allowed_cidrs` uses them.

## Spikes

These must be proven on real accounts before the features that depend on them. Each becomes an
early task and then a conformance or integration test. There are thirteen. Each one's record
is in docs/spikes/; all were run, and the results are in the research items above. Three
were not finished by the spike itself:

- Spike 11 (Agent ID) could not create anything on 2026-11-21: the test tenant refused
  every call. The objects were created on a real tenant on 2026-11-23 and an agent token
  was accepted on 2026-11-24, with OpenTofu only (R13).
- Spike 8 (refresh-only drift) had a local half, run offline, and a cloud half of five
  items. The real deployments have since covered items 1 and 5 on both hosts and item 2 in
  part (an out-of-band change reported; a deleted resource not tried). Not covered: item 3,
  a sensitive attribute changed out of band, and item 4, a drift check of state in the
  other cloud (docs/spikes/refresh-only.md).
- Spike 9 (generated configuration) was run locally with `terraform_data` and
  `hashicorp/random`. Generate has since run end to end on real deployments of both hosts,
  with `terraform_data` only; what `azurerm` and `google` return on import for sensitive
  and write-only attributes, and whether such imports need more read actions, are still
  open (docs/spikes/generate-config.md).

What is still open is listed in spec.md, [Accepted gaps](spec.md#accepted-gaps).

1. Read-only plan with `-lock=false` on both backends, with and without existing state (R8).
2. Azure managed identity → GCP federation from a Container Apps job (R25).
3. Google service account → Azure federation from a Cloud Run job (R26).
4. Event-driven job scaler with managed identity through Terraform (R16).
5. Per-job executor role and zero retries on Cloud Run jobs (R21).
6. FQDN egress rules on Cloud Run Direct VPC egress without an organization (R23).
7. Azure hardened: service endpoints on the delegated subnet and the egress proxy (R19).
8. Refresh-only drift with no submitted code: whether providers that require configuration can
   refresh from state alone; fallback is to require a stored bundle.
9. Write-only and sensitive attributes in generated configuration (R11).
10. Minimal role sets for refreshing the sample estate in each cloud (R27).
11. Provisioning Entra Agent ID blueprints and agent identities from Terraform (R13).
12. Assigning an app role on the audience application with the deployer's permission (R31).
13. Container Apps ingress IP restrictions at no extra cost (R33).

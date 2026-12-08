# Feature Specification: Speculative Plan Platform

**Feature Branch**: `001-speculative-plan-platform`

**Created**: 2026-11-17

**Status**: Implemented on both hosts, and run on real deployments of both hosts and both
profiles, last on 2026-11-26. What has not run on a real deployment, or cannot be tested, is
listed under [Accepted gaps](#accepted-gaps).

**Input**: User description: "A self-hosted platform that lets developers and AI agents run real, read-only OpenTofu/Terragrunt speculative plans of uncommitted code, without being able to apply, take a state lock, or see secrets. Hosted in Azure or in GCP, planning state in either cloud, and deployable to a new subscription or project with one terraform apply. Nothing deferred: plan, drift check, import/generate, every caller type, local and remote MCP."

Everything the input asks for is built. The input's "nothing deferred" describes scope, not
validation: limits accepted for cost or rights are under [Accepted limits](#accepted-limits)
and the [GCP minimal profile's exceptions](#accepted-exceptions-on-the-gcp-minimal-profile),
and what has not run on a real deployment is under [Accepted gaps](#accepted-gaps).

## Terms

- **Unit**: one directory planned as one root module (a Terragrunt unit or a plain OpenTofu root).
- **Workspace**: the isolation boundary. A named set of state locations with exactly one
  read-only plan identity and one runner. Typically one team and environment.
- **Host**: the cloud the platform itself is deployed in (Azure or GCP).
- **State cloud**: the cloud where a unit's state is stored. It can differ from the host.
- **Caller**: whoever asks for a plan. Four types: developer, local AI agent, cloud AI agent,
  service caller. A cloud agent signs in with its CI platform's token (GitHub Actions in the
  reference integration); a service caller signs in with a workload identity of the host
  cloud. A scheduled job that runs in GitHub Actions is therefore a cloud agent by design, not
  a service caller, and does not draw on the service callers' quota or shared pool.
- **Adopter**: the person or team that deploys and operates a copy of the platform.
- **Bundle**: the uploaded snapshot of a caller's working tree.
- **Sample estate**: example infrastructure code and state shipped with the repo, including a
  planted secret, used for demonstration and conformance tests.

## User Scenarios & Testing *(mandatory)*

### User Story 1 - Deploy to a fresh account with one apply (Priority: P1)

An adopter with a new Azure subscription or a new GCP project clones the repo, fills in a small
variables file, and runs one init and one apply. They get a working platform, a first workspace,
and the sample estate to plan against.

**Why this priority**: nothing else can be used or tested until the platform exists, and
"copyable by anyone" is the point of the repo.

**Independent Test**: on an empty subscription and an empty project, run the documented deploy
and then the documented smoke test. Both hosts pass without any manual console step.

**Acceptance Scenarios**:

1. **Given** an empty Azure subscription and an operator with subscription-level rights plus the
   right to register applications, **When** they run the documented init and apply, **Then** the
   platform, one workspace, and the sample estate exist, and the smoke test returns a plan.
2. **Given** an empty GCP project and an operator with project-level rights, **When** they run
   the documented init and apply, **Then** the same outcome holds.
3. **Given** a deployed platform, **When** the operator runs destroy, **Then** every resource
   the deploy created is removed.
4. **Given** either infrastructure tool (Terraform or OpenTofu), **When** the operator deploys
   with it, **Then** the deploy succeeds with no code changes.
5. **Given** the operator lacks a needed right, **When** they deploy, **Then** the failure names
   the missing right before partial resources are left behind where that is detectable.

---

### User Story 2 - Plan uncommitted code and get a redacted result (Priority: P1)

A developer edits infrastructure code, runs one command in the unit's directory, and sees a
real plan streamed back: computed against real state and live infrastructure, with no commit,
push, or branch. They never hold a credential that can read state.

**Why this priority**: this is the core value. Every other operation and caller builds on it.

**Independent Test**: on a deployed host with the sample estate, change a unit locally without
committing, run the plan command, and confirm the output shows the change and the planted
secret does not appear.

**Acceptance Scenarios**:

1. **Given** an authorized developer with uncommitted changes, **When** they run plan in a unit
   directory, **Then** progress (the phase, and while the unit plans a heartbeat with the
   seconds elapsed; no resource address, no count, no values) starts streaming within seconds
   of the run starting; when the unit's plan has succeeded its resource addresses and counts
   (no values) follow, then the redacted plan; a unit that failed shows no addresses or counts;
   and the run ends with an exit status that distinguishes "no changes", "changes", and
   "error".
2. **Given** state containing a secret value, **When** the plan touches that resource, **Then**
   the value does not appear in any output the caller receives.
3. **Given** a plan in progress, **When** the caller's connection drops, **Then** they can
   reattach and receive the remaining output with nothing missing or repeated.
4. **Given** a repo with several units, **When** the caller asks to plan all of them, **Then**
   each is planned and the results come back as one result.
5. **Given** a developer with no assignment to a workspace, **When** they request a plan of its
   unit, **Then** the request is rejected and nothing runs.
6. **Given** a unit that has no state yet, **When** it is planned, **Then** the plan succeeds as
   an all-new plan and no state is created.
7. **Given** the caller asks for a fast plan, **When** it runs, **Then** live refresh is skipped
   and the output says so.

---

### User Story 3 - Prove the guarantees hold (Priority: P1)

A security reviewer runs the conformance suite against a deployment. It attacks each guarantee:
taking a lock, writing state, changing a resource, reading state as a caller, leaking the
planted secret, crossing a workspace boundary, and reaching a destination off the egress
allowlist. Every attempt fails and is reported.

**Why this priority**: without proof, the platform is just another credential with access to
state. This is what makes it safe to hand to developers and agents.

**Independent Test**: run the suite against each host; every attack is denied and the report
lists each guarantee as held.

**Acceptance Scenarios**:

1. **Given** a plan identity, **When** it tries to take a state lock or write state in either
   state cloud, **Then** the cloud denies it, with locking flags deliberately removed.
2. **Given** an apply holds the state lock, **When** a speculative plan runs, **Then** the plan
   completes and the apply is unaffected.
3. **Given** many concurrent plans of one unit, **When** they run, **Then** none blocks another.
4. **Given** any caller identity, **When** it tries to read state storage, the secret store, or
   the platform's own queues and storage directly, **Then** access is denied.
5. **Given** submitted code that tries to run commands, read the environment, call out to the
   network, override credentials, or unmask sensitive values, **When** it is submitted,
   **Then** it is rejected before any of it executes.
6. **Given** submitted code that points at another workspace's state, **When** it is submitted,
   **Then** the run is denied before planning.
7. **Given** a runner, **When** code in it tries to reach a destination not on the allowlist,
   **Then** the connection fails.
8. **Given** a completed run, **When** storage is inspected, **Then** no plan file or raw plan
   data exists.

---

### User Story 4 - Plan state in the other cloud and mixed repos (Priority: P2)

A team keeps some state in Azure and some in GCP, sometimes in one repo. Whichever cloud hosts
the platform, a caller plans any of those units the same way, and one request can cover units
in both clouds.

**Why this priority**: it is what makes one deployment serve a multi-cloud estate, but a
single-cloud adopter gets full value without it.

**Independent Test**: on each host, plan a sample unit whose state is in the other cloud, then
plan a sample repo with units in both clouds in one request.

**Acceptance Scenarios**:

1. **Given** an Azure-hosted platform and a unit with GCP state, **When** it is planned,
   **Then** it succeeds, and no long-lived GCP credential exists anywhere in the deployment.
2. **Given** a GCP-hosted platform and a unit with Azure state, **When** it is planned,
   **Then** it succeeds, and no long-lived Azure credential exists anywhere in the deployment.
3. **Given** a repo with units in both state clouds, **When** the caller plans all units,
   **Then** one combined result is returned.
4. **Given** an adopter with a single cloud, **When** they deploy, **Then** nothing in the other
   cloud is required.

---

### User Story 5 - Onboard and offboard a workspace (Priority: P2)

A platform admin declares a new workspace: its name, its state locations, and who may plan it.
One apply creates its read-only identity and runner and registers its state locations. Callers
then plan its units with no change to their repos.

**Why this priority**: the first workspace ships with the deploy; real adoption needs more.

**Independent Test**: add a second workspace, plan one of its units as an assigned caller, and
confirm the first workspace's identity cannot read the second's state.

**Acceptance Scenarios**:

1. **Given** a deployed platform, **When** an admin adds a workspace and applies, **Then** an
   assigned caller can plan its units without adding anything to their repo.
2. **Given** two workspaces, **When** one's runner tries to read the other's state, **Then** it
   is denied.
3. **Given** a workspace whose state shares a storage container or bucket with others, **When**
   it is onboarded by path prefix, **Then** its identity can read only that prefix.
4. **Given** a unit whose state location is not registered, **When** it is planned, **Then** the
   caller is told the location is not onboarded.
5. **Given** a workspace is removed and applied, **When** a caller requests a plan of its units,
   **Then** the request is rejected and its identity no longer exists.
6. **Given** a unit that depends on outputs from a unit in another workspace, **When** it is
   planned without stand-in outputs, **Then** it is rejected with a message saying how to add
   them.

---

### User Story 6 - A local AI agent checks its own changes (Priority: P2)

A coding agent on a developer's machine edits infrastructure code and validates it through a
local tool interface before proposing the change. It runs as the developer, is identifiable as
an agent in the audit trail, and receives a structured summary it can reason about.

**Why this priority**: agents validating their own infrastructure changes is a headline goal,
and it reuses the developer path.

**Independent Test**: connect an agent to the local tool interface, have it change a sample
unit and request a plan, and confirm it receives a structured summary and the audit record
marks the run as agent-initiated.

**Acceptance Scenarios**:

1. **Given** a signed-in developer, **When** their local agent requests a plan, **Then** it runs
   with the developer's workspace access and is recorded as a local-agent run.
2. **Given** a completed plan, **When** the agent reads the result, **Then** it gets a
   structured summary listing each resource, the action, and the names of changed attributes,
   with only non-sensitive values.
3. **Given** live infrastructure whose names or descriptions contain instruction-like text,
   **When** the summary is produced, **Then** that text appears only as data values.

---

### User Story 7 - Check for drift (Priority: P3)

A caller asks whether live infrastructure has drifted. Both modes need the repository's code,
because the configuration says which state to read and how to configure each provider.
Refresh-only mode compares state with live infrastructure; full mode compares the code with
live infrastructure. A drift check always runs on a commit of the remote repository's default
branch, never on a working tree. Whoever checks drift from a checkout uploads the branch's
latest commit, and the platform records it for each workspace the check runs in; a service or
an agent can then check drift on the workspace's latest recorded commit, or a recorded commit
named by ID, without a checkout. Each workspace is assumed to take its code from one
repository.

**Why this priority**: valuable, but it is a second use of the same plan path.

**Independent Test**: change a sample resource out of band, then run both drift modes and
confirm each reports the change.

**Acceptance Scenarios**:

1. **Given** a resource changed outside of code, **When** a refresh-only drift check runs,
   **Then** the change is reported and state is not modified.
2. **Given** a default-branch commit is recorded for the workspace, **When** a drift check is
   requested without a checkout, **Then** it runs on the workspace's latest recorded commit
   without a new upload, and the result names the commit, who uploaded it, and when.
3. **Given** no default-branch commit is recorded for the workspace (or its files have
   expired), **When** a drift check is requested without a checkout, **Then** the caller is
   told to upload the default branch first.
4. **Given** a recorded latest commit, **When** someone uploads an older commit, **Then** it is
   recorded by ID but the latest does not move backwards.

---

### User Story 8 - Generate code for existing resources (Priority: P3)

A developer or their local agent wants to bring an existing resource under management. They
declare what to import and get generated configuration back, with sensitive attributes replaced
by variable references or placeholders.

**Why this priority**: useful but narrower, and limited to two caller types.

**Independent Test**: import a sample resource that has a sensitive attribute and confirm the
generated code contains no secret value.

**Acceptance Scenarios**:

1. **Given** a developer declares an existing resource to import, **When** they run generate,
   **Then** they receive generated configuration and nothing is imported into state.
2. **Given** the resource has sensitive attributes, **When** code is generated, **Then** those
   attributes are variable references or placeholders.
3. **Given** a cloud agent or service caller, **When** it requests generate, **Then** it is
   rejected.

---

### User Story 9 - Cloud agents and scheduled services plan without stored secrets (Priority: P3)

A cloud-hosted coding agent and a scheduled service (for example a nightly drift job running
with a workload identity of the host cloud) call the platform with their own non-human
identities. Neither stores a secret. Each is limited to its assigned workspaces and to plan
and drift check. Service callers have their own quota so scheduled load cannot starve
interactive use. A scheduled job that runs in GitHub Actions is a cloud agent, not a service
caller, and is limited by the per-caller rate limit and concurrency cap instead. Remote tools
let any caller check status, fetch results, list units, and start a drift check of the
workspace's recorded default-branch commits.

**Why this priority**: it extends reach beyond a developer's machine; the core must exist first.

**Independent Test**: from a sample pipeline, obtain access by federation only, run a plan, and
confirm generate is refused; run a sample scheduled caller past its quota and confirm an
interactive plan still starts promptly.

**Acceptance Scenarios**:

1. **Given** a cloud agent in an authorized repository, **When** it requests a plan using only
   its platform-issued identity token, **Then** the plan runs and no stored secret was used.
2. **Given** the same agent in an unauthorized repository, **When** it requests a plan,
   **Then** it is rejected.
3. **Given** an Azure-hosted platform, **When** an adopter chooses directory-managed agent
   identities for cloud agents, **Then** each agent identity is limited to its workspace and
   has a named human sponsor.
4. **Given** a service caller at its quota, **When** it submits more runs, **Then** they are
   refused or delayed and interactive plans are unaffected.
5. **Given** any authorized caller, **When** it uses the remote tools, **Then** it can get
   status, get results, list the units of a bundle it uploaded or of a workspace's recorded
   default-branch commit, and start a full drift check of the workspace's latest recorded
   commit (or one named by ID), which names the commit and who uploaded it; it cannot upload
   working tree code through them. Recorded commits need the drift operation in the
   workspace.

---

### User Story 10 - Opt in to the hardened profile (Priority: P3)

A security-conscious adopter turns on the hardened profile to add a name-based egress
allowlist for runners and network-restricted access to platform storage and secrets. Rate
limits are enforced by the platform itself on both profiles. Managed gateway and firewall
products are not part of either profile because their fixed cost exceeds the idle cost limit.

**Why this priority**: the default profile already upholds the guarantees; this adds depth.

**Independent Test**: deploy each host with the hardened profile and pass the same smoke and
conformance suites, plus the hardened-only checks.

**Acceptance Scenarios**:

1. **Given** the hardened profile, **When** the platform is deployed, **Then** runners can reach
   only allowlisted destinations by name, and platform storage and secrets accept traffic only
   from the platform's network.
2. **Given** either profile, **When** a caller exceeds its rate limit, **Then** it is throttled
   without affecting others.
3. **Given** the documentation, **When** an adopter compares profiles, **Then** every security
   difference and its approximate running cost is listed.

---

### Edge Cases

- The state location cannot be worked out from the code: the caller is asked to name the
  workspace, and the real location is still verified before planning.
- A caller edits the code to point at a different state location: it only works if they are
  authorized for that workspace; otherwise it is denied.
- The bundle contains binaries, symlinks, oversized files, paths that escape the repo, or a
  decompression bomb: rejected with a clear message, never silently dropped.
- Files ignored by version control or tool caches are in the working tree: they are left out.
- Two identical requests arrive together: they share one run.
- A runner crashes or exceeds its time limit: the caller gets a terminal error status; the run
  is not retried automatically.
- A provider or module the code needs is not approved: rejected, naming what is missing.
- A plan needs a secret-returning read that the read-only identity is not granted: the plan
  fails for that resource with a message naming the missing permission.
- A third-party provider needs credentials: only platform-managed read-only credentials are
  used, and their values are scrubbed from output.
- The host cloud is unavailable: plans are unavailable; the adopter's CI/CD is unaffected.
- An apply changes state while a plan is running: the plan may show slightly stale results.
- A secret appears in output in an encoded form: recognized encodings are scrubbed too.
- The caller's sign-in expires mid-stream: the run continues, and the caller can reattach after
  signing in again.

## Requirements *(mandatory)*

### Functional Requirements

There are 59, FR-001 to FR-059, grouped by topic. A requirement added later kept its number,
so the numbers are not in order within every group.

**Deployment and operation**

- **FR-001**: The platform MUST be deployable hosted in Azure and hosted in GCP, each from a
  single apply with a small variables file and no manual console steps.
- **FR-002**: Deployment MUST require no more than subscription-level rights in Azure, plus
  the right to register applications in the directory, or project-level rights in GCP.
- **FR-003**: Deployment MUST work with both Terraform and OpenTofu. Destroy MUST remove
  everything the deploy created, and the documentation MUST list the project-wide settings
  the deploy changed that destroy does not restore. On GCP destroy can need a second pass
  ([Accepted limits](#accepted-limits), 5).
- **FR-004**: Deployment MUST work without the adopter building anything, using published,
  signed releases, and MUST also offer a build-from-source path for adopters who change the
  approved providers, modules, or tool versions.
- **FR-005**: The platform MUST offer a `minimal` profile (default) and a `hardened` profile,
  and FR-010 to FR-027 and FR-049 to FR-059 MUST hold in both, except where this
  specification records an exception or a limit for a host and profile: runner egress on the
  Azure minimal profile (FR-016), the GCP minimal profile's exceptions to FR-016, FR-044,
  FR-052, FR-056, and FR-057 ([Accepted exceptions](#accepted-exceptions-on-the-gcp-minimal-profile)),
  and the paths the hardened profiles leave open ([Accepted limits](#accepted-limits), 1).
- **FR-006**: The repo MUST include a sample estate with state in both clouds, a planted secret,
  and a stand-in for the adopter's apply identity, deployable alongside the platform. It is
  off by default, because the stand-in apply identity can write the sample state.
- **FR-007**: A single-cloud adopter MUST NOT need an account in the other cloud.
- **FR-008**: Admins MUST be able to add, change, and remove workspaces declaratively: name,
  state locations (whole containers or path prefixes), caller assignments, and the third-party
  credentials it may use.
- **FR-009**: Tool versions used for planning MUST be set in one place and be overridable by the
  adopter to match their CI/CD.

**Guarantees**

- **FR-010**: Plan identities MUST have no permission to change resources, write state, or take
  a state lock in either cloud, and every run MUST additionally disable locking.
- **FR-011**: Callers MUST have no direct access to state, secret stores, or platform storage.
- **FR-012**: Each workspace MUST have its own plan identity that can read only that
  workspace's state, in either cloud.
- **FR-013**: Access to the other cloud MUST use short-lived federated identity only; no
  long-lived cloud credential may be stored.
- **FR-014**: Submitted code MUST pass a source policy before any of it is evaluated. The
  policy MUST deny, at minimum: command execution and hooks, environment reads outside an
  allowlist, external and unapproved network data sources, reading other state directly,
  unmasking sensitive values, file reads outside the bundle, overriding provider credentials or
  endpoints, unapproved providers or module sources, and cross-workspace dependencies without
  stand-in outputs.
- **FR-015**: The platform MUST determine a unit's real state location from its fully evaluated
  configuration, evaluated only after the source policy passes and only inside the runner of
  the workspace named in the request, and MUST deny the run unless that location is registered
  to that workspace. A workspace named by a caller MUST be treated as a claim.
- **FR-016**: Runners MUST obtain providers only from a platform-controlled source and modules
  only from allowlisted sources. Runners MUST reach only allowlisted destinations on every host
  and profile except the Azure minimal profile, where this exception MUST be documented. On
  the GCP minimal profile the allowlist is every Google API (`*.googleapis.com`) and nothing
  else; see [Accepted exceptions](#accepted-exceptions-on-the-gcp-minimal-profile). On the
  hardened profiles two paths stay outside the allowlist ([Accepted limits](#accepted-limits),
  1).
- **FR-017**: Credentials for cloud and third-party access MUST be supplied by the platform
  from admin-owned configuration; nothing in a bundle may influence them.
- **FR-018**: All output returned to callers MUST be redacted by secret scanning and by exact
  removal of every secret the runner loaded, including common encodings.
- **FR-019**: The plan file and raw plan data MUST never be stored or returned, and the run
  environment MUST be destroyed when the run ends.
- **FR-020**: A run's results MUST be visible only to its requester and platform admins.
- **FR-021**: Every request that starts a run, changes something, or is refused for a
  signed-in caller MUST be audited with caller type, identity, workspace, operation, bundle
  fingerprint, source revision and dirty flag, policy outcome, and result, and so MUST each
  finished run. The first time each caller fetches a run's result is audited once. Status
  polls, `whoami`, and unit listings are not audited. Refusals of callers who are not
  authenticated are stored as audit records up to a fixed number a minute, by design, and
  counted in aggregate beyond that. Audit events MUST also be sent to a log that the
  platform's own service identity can't alter. A caller's first read of a run's output is
  either its result (REST or the remote `get_result` tool) or plan output on the run's event
  stream, whichever comes first. The record is written before the marker that suppresses the
  next one, so a failure can repeat a first-read record but never lose it; first reads at the
  same moment on different API instances may each write one. Each record says what the
  request did (its action) and, for a drift run, which commit's code it used and who uploaded
  it.
- **FR-049**: A runner identity MUST have no access to the platform's shared records
  (workspaces, assignments, runs, audit). It MUST be limited to reading its own workspace's run
  inputs and creating, never overwriting or deleting, output under its own
  workspace's runs (not only the run it is executing; see accepted limits).
- **FR-050**: The code submitted for a run MUST be readable only by the runner of that run's
  workspace.
- **FR-051**: Access to platform storage and the secret store MUST be logged, and the
  documentation MUST tell adopters how to log access to their state storage.

**Callers and access**

- **FR-022**: Every request MUST be authenticated and then authorized for the specific
  workspace and operation according to caller type.
- **FR-023**: Developers MUST sign in interactively with the host's identity system and MUST
  need no cloud resource permissions.
- **FR-024**: Local agents MUST run with the developer's access while being distinguishable
  from the developer in the audit trail.
- **FR-025**: Cloud agents MUST authenticate by federating their platform-issued token, with no
  stored secret, restricted to named repositories. On the Azure host, adopters MUST also be
  able to use directory-managed agent identities, one per workspace, each with a human sponsor,
  through a switch in the Azure deployment that is off by default because it needs
  directory-level rights.
- **FR-026**: Service callers MUST authenticate with their own workload identity and MUST each
  have a quota and concurrency cap. Jobs that authenticate with a CI platform's token,
  scheduled or not, are cloud agents (FR-025).
- **FR-027**: Operations by caller type MUST be: developer and local agent — plan, drift check,
  import/generate; cloud agent and service caller — plan and drift check only.
- **FR-028**: Admins MUST be able to set rate limits, quotas, and allowed operations by
  configuration. On the `minimal` profile one request rate limit applies uniformly to every
  caller and is counted by each API instance separately, so the effective limit is up to the
  setting times the API's maximum instance count; this is accepted for the minimal profile.
  Concurrency caps and service-caller quotas MUST hold across instances.

**Operations**

- **FR-029**: Callers MUST be able to plan the current unit or all units under a directory,
  from uncommitted code, with no commit, push, or branch.
- **FR-030**: Routing a request to the right workspace MUST need no configuration in the
  caller's repo. When the location cannot be resolved, the caller MUST be able to name the
  workspace, subject to the same authorization and location checks.
- **FR-031**: A request covering units in several workspaces or state clouds MUST be split and
  returned as one combined result.
- **FR-032**: The bundle MUST preserve the repo's layout, include only infrastructure code file
  types, honor version-control ignore rules, and upload only content the platform has not seen.
- **FR-033**: The platform MUST validate every bundle server-side and reject binaries,
  symlinks, special files, path escapes, oversized content, and decompression bombs.
- **FR-034**: Progress MUST stream while the run is in progress and the redacted result MUST
  follow on completion; raw tool output MUST never be streamed. A caller MUST be able to
  reconnect or attach by run identifier with no gaps or duplicates.
- **FR-035**: Exit status MUST distinguish no changes, changes present, and error.
- **FR-036**: Identical concurrent requests from the same caller MUST share one run.
- **FR-037**: Callers MUST be able to skip live refresh for a faster plan.
- **FR-038**: The platform MUST support refresh-only and full drift checks. A drift check needs
  the repository's code and runs on a commit of the remote repository's default branch, never
  on a working tree. A drift check that uploads a commit records it, per workspace, with its
  uploader and time; the workspace's latest recorded commit is replaced only by a later
  commit, so it never moves backwards. Services and agents with the drift operation in the
  workspace can check drift on the latest recorded commit, or one named by ID, without a
  checkout, and every result names the commit and who uploaded it. A GitHub Actions caller's
  upload is recorded only when it is the commit its token was issued for. One repository per
  workspace is assumed. A recorded commit other than the latest expires with run output; the
  latest is kept, though its files can expire and must then be uploaded again.
- **FR-039**: The platform MUST support import/generate, returning generated configuration with
  sensitive attributes replaced, and MUST NOT change state.
- **FR-040**: A unit with no existing state MUST be plannable without creating state.
- **FR-041**: The adopter's own plan policies MUST be evaluated on each plan and their result
  included in the output. The runner image carries a starter policy, and an adopter can build
  its own policy into a custom runner image; an adopter MUST also be able to supply its policy
  without building an image, as an archive in platform storage pinned by its SHA-256 digest,
  which the runner verifies before evaluating it.
- **FR-042**: Agents MUST receive a structured summary: resource, action, changed attribute
  names, and non-sensitive values only, with all values treated as data.
- **FR-043**: Dependencies between units in the same workspace MUST resolve from real state.
  Cross-workspace dependencies MUST use stand-in outputs.
- **FR-044**: Units that use third-party providers MUST be plannable using workspace-assigned,
  platform-held read-only credentials. On the GCP minimal profile only providers that call
  Google APIs can refresh, because runners reach no other host (accepted exception).

**Interfaces**

- **FR-045**: The platform MUST provide a command-line tool, a local agent tool interface that
  can upload a working tree, a programmatic interface, and remote agent tools for status,
  results, unit listing, and drift checks.
- **FR-046**: Error messages MUST say what was denied, by which check, and what the caller can
  do about it, without revealing protected data.

**Platform hardening**

- **FR-052**: Platform storage MUST accept identity-based access only (no shared keys, no
  public access), MUST require current transport encryption, and MUST enforce retention
  automatically. GCP minimal: Cloud Storage still accepts HMAC-signed requests (accepted
  exception 2).
- **FR-053**: Deployment MUST NOT store secret values or create keys or client secrets for any
  platform identity, so the deployment's own state holds nothing sensitive.
- **FR-054**: Deployed images MUST be referenced by immutable digest. Releases MUST carry build
  provenance, the build MUST scan for known vulnerabilities, and adopters MUST be able to pull
  images through a registry in their own account.
- **FR-055**: The API MUST authenticate before doing any expensive work, MUST bound request
  sizes and its own scale-out, and MUST offer an optional client IP allowlist where the host
  provides one at no fixed cost.
- **FR-056**: Every resource that can be tagged or labelled MUST be tagged or labelled, and
  each module's documentation MUST list the resource types that can't be. The deployment MUST
  offer a spending budget where the host allows it at subscription or project level, and MUST
  cap log ingestion. GCP: no budget, because it needs billing-account permission, and no
  ingestion cap, which a project can't set (accepted exception 4).
- **FR-057**: Only assigned users MUST be able to obtain a token for the platform. Cross-cloud
  token audiences MUST be restricted to runner identities. Device-code sign-in MUST be off by
  default. GCP: Google issues ID tokens to any identity; the API's audience and
  assignment checks refuse unassigned callers (accepted exception 3).
- **FR-058**: The documentation MUST describe a remote backend for the deployment's own state,
  recommend a dedicated subscription or project for the platform, and show how workload owners
  grant read access to plan identities without giving the deployer rights on their scopes.
- **FR-059**: Each host MUST offer a per-workspace switch, off by default, that keeps one runner
  of that workspace waiting so a run starts without the container start delay. The warm runner
  MUST use the workspace's own identity and egress path, MUST handle at most one run per
  container and then exit, and MUST never execute a run of another workspace. The normal job
  MUST remain the fallback, and no run may be executed twice or lost. Its fixed cost MUST be
  documented.


**Verification**

- **FR-047**: The repo MUST include a conformance suite that attempts to violate FR-010 to
  FR-020, FR-049, and FR-050 against a live deployment on each host and reports each result.
- **FR-048**: The repo MUST include a scheduled or on-demand check that fails if any plan
  identity gains a write, lock, or cross-workspace permission, if any runner identity can
  reach the shared records, if any caller gains access to state or secrets, or if any platform
  identity has a key, client secret, or other long-lived credential.

### Accepted exceptions on the GCP minimal profile

A GCP deployment into one project, with no organization and no billing-account rights, can't
meet these requirements in full. Each exception was decided on 2026-11-20 under the owner's
delegation ([docs/decisions.md](../../docs/decisions.md#how-these-decisions-were-made)); the
documentation states each one, and the conformance report lists the first two as documented
exceptions.

1. **Runner egress (FR-016, FR-044).** Runners reach every Google API (`*.googleapis.com`)
   and no other host. So the GCP minimal profile supports Google providers only, and code that
   got past the source check could copy what its workspace's identity can read to a bucket in
   another project. Closing that needs VPC Service Controls, which exist only at organization
   level, or a paid proxy above the idle-cost limit.
2. **Shared keys (FR-052).** Cloud Storage accepts HMAC-signed requests. Only the organization
   policy `storage.restrictAuthTypes` refuses them; setting it is an adopter step for
   adopters with an organization. The deployment creates no HMAC key, and the permission
   check fails if a platform identity has one.
3. **Token issuance (FR-057).** Google issues ID tokens to any Google identity, so only the
   Plan API's audience and assignment checks refuse an unassigned caller. That is enough,
   because a token gets nothing without an assignment.
4. **Budget and log cap (FR-056).** The deployment creates no budget alert, because that needs
   billing-account permission; creating one is an adopter step. Cloud Logging has no ingestion
   cap a project can set. What is built instead: the API's request logs (below status 500) are
   kept out of the default log bucket, and the audit lines go to their own log bucket, so a
   flood of requests can't push them out.

### Accepted limits

Limits of the platform as built that are accepted, each with its reason and the alternative
for an adopter who can't accept it. They were decided under the owner's delegation
([docs/decisions.md](../../docs/decisions.md#how-these-decisions-were-made)); the same list is
in [docs/decisions.md](../../docs/decisions.md#accepted-limits) and
[docs/security-model.md](../../docs/security-model.md#accepted-limits).

1. **The hardened profiles leave two paths open (FR-005, FR-016).** On Azure the Storage and
   Key Vault service endpoints let a runner reach any storage account or vault in the region
   without passing the proxy. Reason: they are what let the platform's own storage and vault
   firewalls admit the runners' subnet. Alternative: private endpoints instead, about 22 USD a
   month for three, which the root does not create. On GCP a runner still reaches every Google
   API, and Secret Manager and Firestore have no network control. Reason: a project without an
   organization has no control for either. Alternative: an organization with VPC Service
   Controls around the project.
2. **`local_agent` is self-declared on GCP (FR-024).** On the Azure host a local agent's
   token comes from a separate client application; on the GCP host every developer token
   comes from the same gcloud client, so the agent marks itself with a request header and a
   developer's tool can leave it out. Reason: a second client on GCP needs a console step,
   since Google's API for creating OAuth clients is gone and its replacement needs an
   organization. The mark is for the audit trail on both hosts, never a boundary: a local
   agent has its developer's access. Alternative: run the agent as a cloud agent or service
   caller with an assignment of its own.
3. **A developer with the drift operation can record a commit (FR-038).** Anyone with
   `drift` in a workspace can upload a commit as the default branch's latest, and others then
   check drift on that code. Reason: the platform has no access to the repository and can't
   verify that a commit is on its default branch; only a GitHub Actions caller's upload is
   bound to the commit its token names. Every result names the commit and its uploader.
   Alternative: give `drift` only to a CI identity that runs on the default branch, and plan
   to developers.
4. **Two of twelve Azure plans took 20 and 30 minutes (SC-002).** The 30-minute one was a
   CLI fault, since fixed. The 20-minute one was Container Apps: it kept an execution whose
   runner had already exited marked as running for 19 minutes, and the job's scaler counts
   running executions against queued runs, so the workspace's next run waited for it.
   Reason: the platform can't tell such an execution from a run in progress. The job's
   replica timeout (the run time limit plus 5 minutes) bounds the wait. Alternative: a
   shorter `run_timeout_minutes`, or the warm runner, which takes runs from the queue without
   the scaler. Measured on a real Azure deployment on 2026-11-23, and run on the hardened
   profile on 2026-11-24: a waiting instance printed the runner's first line 3.1 to 5.3
   seconds after the command. It is a partial alternative: the instance exits after each
   run and Container Apps restarts it with a back-off, so of 12 runs back to back 7 were
   still served by the job, and those still depend on the scaler.
5. **Destroying a GCP deployment changes project-wide settings and needs two passes
   (FR-003).** Destroy turns the project's Data Access audit logs for Cloud Storage, Secret
   Manager, and Firestore off for the whole project, and does not give the default compute
   service account back the Editor role the deploy removed; and Cloud Run holds addresses in
   the runner subnet for about two hours after the last job ran, so a second `destroy` removes
   the network. Reason: those settings exist only at project level, and the address hold is
   Cloud Run's. Alternative: one deployment per dedicated project, and
   `deprivilege_default_service_accounts = false` to leave Editor alone.
6. **No GCP organization or billing-account rights were available.** The adopter steps that
   close GCP minimal exceptions 1 to 3 (VPC Service Controls, the organization policy
   `storage.restrictAuthTypes`, an internal-only OAuth consent screen) and the budget of
   exception 4 have never been tried. Reason: the test project has no organization, and the
   deployer has no billing-account rights. Alternative: an adopter with an organization
   applies and checks them; the documentation describes each.
7. **Cloud Run's job-run quota bounds a burst on GCP.** A project may start 60 job runs a
   minute in a region by default, and the API retries a refusal for 90 seconds, so a burst of
   more than about 150 runs at once has some refused with "try again"; nothing runs twice or is
   lost silently. Reason: a project quota, and every run, warm-served or not, starts a job.
   Alternative: ask Google for a higher quota.
8. **One Container Apps environment per Azure subscription.** The subscriptions tested allowed
   one environment in all, and the platform needs it. Reason: a subscription limit Azure
   sets. Alternative: a dedicated subscription for the platform (recommended anyway), or a
   quota request (not tried).
9. **No CI runner with a fixed address deployed the Azure hardened profile.** On the hardened
   profile the machine that applies must be in `hardened.operator_cidrs`, because Terraform
   writes records through the storage account's firewall; every hardened apply so far ran
   from an operator's own address. Reason: none was available for testing, and a fixed
   address for CI has a cost of its own. Alternative: a self-hosted CI runner with a fixed
   address in `operator_cidrs`, or apply from an operator's machine.

### Key Entities

- **Workspace**: name, state locations, plan identity, runner, caller assignments, assigned
  third-party credentials.
- **State location**: a storage container or bucket, optionally narrowed to a path prefix, in
  one state cloud; registered to exactly one workspace.
- **State-location registry**: the mapping from state locations to workspaces, maintained by
  workspace onboarding.
- **Caller**: an identity with a caller type and a set of workspace and operation assignments.
- **Bundle**: content-addressed snapshot of a working tree, with source revision and dirty flag.
- **Run**: one operation on one workspace: requester, operation, scope, status, exit status,
  redacted output, structured summary, policy result.
- **Policy set**: source policy, location rule, and the adopter's plan policy.
- **Approved catalog**: the providers, module sources, `data "http"` hosts, environment
  variable names, refused data source types allowed anyway, and egress destinations runners
  may use.
- **Audit record**: the durable record of a request and its outcome.

## Success Criteria *(mandatory)*

### Measurable Outcomes

- **SC-001**: A new adopter goes from an empty subscription or project to a first successful
  plan in under 60 minutes on the default profile, following only the README.
- **SC-002**: For a single unit on a warm platform, the CLI reports the run accepted within 10
  seconds of the command, and a single-unit plan of the sample estate finishes in under 4
  minutes. With the optional warm runner switched on for a workspace, the developer also sees
  the runner's first line of output within 60 seconds of the command.
- **SC-003**: 100% of conformance attacks are denied on both hosts and both profiles. On the
  hardened profiles this was first reached in a single full run on 2026-11-26
  ([Accepted gaps](#accepted-gaps)).
- **SC-004**: The planted secret appears in zero bytes of caller-visible output across every
  operation and caller type.
- **SC-005**: 200 concurrent plans across workspaces complete with zero lock conflicts and no
  effect on a concurrent apply.
- **SC-006**: Onboarding a workspace takes one configuration change and one apply, with zero
  changes to the planned repos.
- **SC-007**: Every capability in this spec passes its acceptance scenarios on both hosts, or
  the gap is listed in the documentation with a reason.
- **SC-008**: An idle deployment costs under 50 USD a month at list price on both the minimal
  and the hardened profile, with a goal of zero idle cost on both (scale to zero, free tiers).
  The documentation states the expected idle and per-plan cost of each profile on each host.
  Switches that are off by default and carry their own fixed charge (the warm runner, the
  image mirror) are outside this limit; the documentation and the deployment's cost output
  state each one's monthly charge. On Azure the hardened profile meets the limit only with a
  burstable proxy size, which a subscription may have no quota for; the preflight says so
  and names what the fallback costs.
- **SC-009**: An AI agent completes the loop of change, plan, read summary, and revise without
  human help in the sample scenario.
- **SC-010**: 100% of the requests FR-021 requires to be audited have an audit record: every
  request that starts a run, changes something, or is refused for a signed-in caller, every
  finished run, and each caller's first read of a run's output (its result, or plan output seen
  on the event stream). Concurrent first reads may write duplicate records but never lose one.
  Refusals of unauthenticated callers are stored up to the per-minute cap and counted beyond
  it.

## Assumptions

- The planning engine is OpenTofu with Terragrunt, and plain OpenTofu root modules are also
  supported. Running the Terraform binary as the planning engine is out of scope; Terraform is
  supported for deploying the platform itself.
- State cloud support covers Azure blob storage and Google Cloud Storage backends. Other
  backends are out of scope.
- Callers sign in with the host cloud's identity system: the directory tenant on the Azure
  host, Google identities on the GCP host. Directory-managed agent identities apply to the
  Azure host only; the GCP host uses token federation for cloud agents.
- The reference cloud-agent integration is GitHub's token issuer; other issuers are
  configurable but not tested.
- The adopter's CI/CD, apply identities, and state are theirs. The platform is only granted
  read access to state and never changes how CI/CD works.
- For existing shared state containers, the adopter chooses per workspace between a dedicated
  container and a path-prefix scope. Both are supported.
- Third-party read-only credentials are assigned per workspace. An adopter may assign one
  credential to several workspaces, which is a documented reduction in isolation.
- Units with no state are planned against an empty state held only inside the run.
- Scheduling of drift checks belongs to the caller's own scheduler; the platform runs checks on
  demand.
- Redacted plan output (names, identifiers, settings) may be sent to AI model providers when
  agents use the platform. Adopters accept this by enabling agent callers.
- A determined insider may encode readable, non-secret data into plan text. This is limited to
  what one workspace's read-only identity can see and is recorded in the audit trail.
- Run output and audit records are kept for 30 days and 1 year respectively by default, both
  configurable.
- Real cloud accounts for both hosts are provided by the owner for integration and
  conformance testing: one Azure subscription in one tenant, and one GCP project with no
  organization and no billing-account rights. What they can't test is under
  [Accepted gaps](#accepted-gaps).

## Accepted gaps

What is built but has not run on a real deployment, or cannot be tested with the accounts
available, each with the reason and what would close it. Everything here is covered by unit
tests, the local harness, or offline Terraform tests (`make tf-test`) unless it says
otherwise. This list is the full one; the adopter documentation names the items an adopter
needs to know. The records of what did run are in
[docs/validation.md](../../docs/validation.md),
[docs/validation-azure.md](../../docs/validation-azure.md) and
[docs/validation-gcp.md](../../docs/validation-gcp.md).

The entries marked "recorded on 2026-11-25" were added by an audit of this specification
against those records. Accepting each of them as a gap, instead of closing it, was decided
under the owner's delegation
([docs/decisions.md](../../docs/decisions.md#how-these-decisions-were-made)); the owner
confirmed the entries on 2026-11-27, as they stood after the run of 2026-11-26.

**Cannot be tested with the accounts available** (one Azure subscription in one tenant, one
GCP project with no organization and no billing-account rights, and a private GitHub
repository):

- **Regions other than East US and us-central1.** Every real deployment used those two.
  Prices, quotas, and the sizes a region offers differ elsewhere.
- **Token issuers other than GitHub's** for cloud agents. Other OIDC issuers are configurable,
  but none was available.
- **OIDC sign-in for a deploy from CI** (docs/deploy-production.md). The repository is on
  GitHub, and on 2026-11-26 a deployment of each host trusted it for callers, but no
  deployment's state backend or deployer identity is connected to it. Closed by connecting
  them to the repository and applying from a workflow.
- **GitHub Actions against a live deployment, in part** (narrowed on 2026-11-26). A real job
  of this repository signed in to a deployment of each host with its own OIDC token and was
  recorded as `cloud_agent` with plan and drift on the trusted workspace: plans of two units
  and of `--all` (four units) ran, exit 2; a plan of another workspace's unit, `generate`, a
  drift check of a commit the token does not name, and a token for another audience were
  each refused, exit 4. It used a temporary workflow with the example workflow's commands
  (the same install, the same token request), not the example file's own events, and planned
  from an estate repository of its own, because `iac` bundles the whole git working tree and
  this repository holds the source check's denied fixtures. While the repository is private
  the example's install step cannot fetch the module through the public proxy; the job used
  its read token (`GOPRIVATE`). GitHub issues this repository's OIDC subject in the form with
  numeric IDs, `repo:<owner>@<owner id>/<repo>@<repository id>:ref:...`. The scheduled
  permission check (`.github/workflows/permcheck.yml`) ran from GitHub against the GCP
  deployment through a workload identity pool and reported no findings (2 workspaces, 3
  callers, 75 grants); before a fix to the check it wrongly reported the runner's tightened
  create condition as two findings (fixed, with tests). Still open: the example file on its
  own `pull_request` and default-branch events; a drift check that succeeds from GitHub
  (it needs the workflow on the default branch); and the permission check on Azure, **not
  run from GitHub on Azure; needs `Application.Read.All` with admin consent**: the OIDC
  sign-in succeeded, but the check stopped at its first Microsoft Graph read (403), and
  owning the platform's applications is not enough. The owner decided on
  2026-11-27 not to grant that tenant-wide permission for the test run. The same check passes from the deployer's sign-in inside the
  conformance suite. Closed by the example workflow on the default branch of a repository a
  deployment trusts, and, on Azure, by that Graph permission. The release workflow ran for
  `v0.1.0` on 2026-12-08 and the weekly base image check runs on its schedule; what is left
  is a real deployment that runs the release images.
- **The Azure hardened profile at its default proxy size** (`Standard_B2pts_v2`), and so
  the profile's idle cost within the limit of SC-008. The test subscription has no quota for
  any burstable family; self-service requests were refused, and the owner decided not to
  file a support ticket. The hardened runs use `Standard_D1pls_v7`, from a family with
  quota. No hardened idle cost was read from a bill: computed from list prices, the profile
  costs about 55 USD a month at the size that ran, above the 50 USD target, and about 30 USD
  at the default size, which has never been deployed. Closed by a run in a subscription with
  burstable quota. (Cost figures recorded on 2026-11-25.)
- **Azure state in another subscription.** The test tenant has one subscription.
- **GCP bucket IP filtering** (`hardened.restrict_platform_storage`). It needs
  `roles/storage.admin` besides Owner, which the test deployer does not hold; it is off by
  default for that reason.
- **GCP controls above the project**: VPC Service Controls, the organization policy
  `storage.restrictAuthTypes`, an internal-only OAuth consent screen, and a billing budget
  ([Accepted limits](#accepted-limits), 6).
- **A write to a bucket in another GCP project** (the conformance suite's attempt for the
  GCP egress exceptions; recorded on 2026-11-25). The suite reports it "not testable" on
  every GCP run: the test project is the only one, so there is no foreign bucket to name in
  `SPECPLAN_GCP_FOREIGN_BUCKET`. So the exception's own statement, that code which got
  past the source check could copy what its identity reads to a bucket in another project,
  has never been attempted. Closed by a second project with a bucket the suite may try to
  write to.
- **Interactive sign-in by more than one person**: the Entra browser and device-code
  sign-ins and the sign-in through an adopter's own Google OAuth client each ran once, by the
  owner, on 2026-11-23. Guest accounts, personal Microsoft accounts and other tenants were
  not tried.

**Built, not yet run on a real deployment** (time and cost, unless an entry gives another
reason):

- **Terraform for live applies** beyond the deploy tests (narrowed on 2026-11-26). The deploy
  tests applied and destroyed the minimal profile with Terraform on GCP (2026-11-19 and
  2026-11-26) and on Azure (2026-11-20 and 2026-11-26, the second with Entra Agent ID on and
  destroyed in one pass); on Azure a root with only the Agent ID module was also applied and
  destroyed with Terraform. The hardened profiles, the warm runner, cross-cloud state, and
  the policy archive were applied with OpenTofu only; on the GCP hardened profile Terraform
  ran `plan -destroy` against a copy of the state on 2026-11-24 and applied nothing. `make
  tf-validate` and `make tf-test` run both tools on every root. Closed by one apply and
  destroy of each remaining opt-in with Terraform.
- **No `tests/e2e` deploy test on a hardened profile** (recorded on 2026-11-25).
  `TestAzureDeployApplySmokeDestroy` and `TestDeployGCP` deploy the minimal profile with
  each tool, and since 2026-11-26 onboard and offboard a workspace and check that nothing is
  left after `destroy`; the hardened deployments were applied by hand with OpenTofu.
  Reason: the tests were written for the minimal profile and no hardened variant was built;
  on Azure one would need the test's machine in `hardened.operator_cidrs` and a proxy size
  with quota. Closed by a hardened variant of each deploy test.
- **The source check of downloaded modules** (runner contract step 6b) refusing a module on
  a real deployment. The check of the files Terragrunt generates has run: on 2026-11-23 it
  wrongly denied every plan that read a dependency's outputs, on both hosts; it was fixed,
  and held on the hardened profile of each host on 2026-11-24.
- **The image mirror** (`image_mirror`) on either host, and a published release.
- **The GCP warm runner with a run in flight while its instance is replaced** (on Azure
  this ran), and on Azure the billing basis of a waiting replica. What a container restart
  renews was measured with a stand-in. The warm runner has otherwise run on both profiles of
  both hosts.
- **On the Azure hardened profile**: Azure's own patch schedule for the proxy VM (an
  assessment and an install were started on demand), and a command run inside a warm
  instance (Azure refused it; egress was checked from an app built from the same
  definition). The default proxy size is above.
- **Entra Agent ID** (`enable_agent_id`): the blueprints, principals and agent identities
  were created on a real tenant on 2026-11-23, and on 2026-11-24 a token issued to an agent
  identity was accepted by the Plan API as a cloud agent (plan and drift in its workspace;
  another workspace and `generate` refused; audited); on 2026-11-26 the same held again on
  the hardened profile, and a full deployment with Agent ID on, applied with Terraform, was
  destroyed in one pass with no blueprint or agent identity left (narrowed on 2026-11-26).
  Not run: a deployer that is a user and not a service principal.
- **The destroys of the two deployments left running on 2026-11-23** (recorded on
  2026-11-25). One minimal deployment on each host was left up for the owner's interactive
  sign-in. The validation pages record that they were left, and that on 2026-11-24, after
  the hardened runs, each account held nothing of the platform; they do not record those
  two destroys themselves: their passes, times, or errors, nor the second pass the GCP
  network needs about two hours after the last job. (The Azure page says only, in passing,
  that the destroy of 2026-11-23's deployment stalled on its Agent ID objects; the GCP
  hardened deployment of 2026-11-24 has its second pass recorded.) Reason: the sessions
  that destroyed them wrote no teardown section. Nothing closes this after the fact; a
  later run records its teardown in full.
- **Recovery of a half-destroyed GCP hardened deployment** by a targeted apply of the three
  protected resources (documented; only possible for a deployment applied before `destroy`
  was refused at plan time).
- **Whether a new GCP project has the two preflight APIs on by default** (no new project was
  available).
- **Drift checks of a unit whose state is in the other cloud** (the cloud half of the
  refresh-only spike, docs/spikes/refresh-only.md, item 4; recorded on 2026-11-25, narrowed
  on 2026-11-26). The Azure host checked its unit with `gcs` state, refresh-only and full,
  and found no drift (exit 0): the unit manages only a `terraform_data`, so no out-of-band
  change could be made for it in Google Cloud. A GCP host checking state in Azure has not
  run: it needs deployments of both hosts with federation at the same time. Closed by one
  drift check of the mixed estate on a GCP host, and one on either host with a change made
  out of band in the other cloud. (The spike's items 2 and 3, a sensitive attribute changed
  out of band and a resource deleted out of band, ran on both hosts on 2026-11-26: below.)
- **Generate with a real cloud provider** (`azurerm`, `google`; recorded on 2026-11-25,
  narrowed on 2026-11-26). On 2026-11-26 an import of an `azurerm_key_vault_secret`
  (`azurerm` 5.14.0) and of a `google_secret_manager_secret_version` came back with the
  sensitive value and its write-only form each replaced by a variable declared `sensitive`,
  the value in no line of the output (on GCP, nothing was written to state). For both types the
  generated block sets both forms, which the provider refuses together, so the plan that
  follows generation fails and the run exits 1, as OpenTofu's own generation does; on GCP
  the redactor also masks the secret's non-secret name (`secret = "projects/..."`). Both are
  recorded as known limits (docs/decisions.md). In both runs the plan identity could read
  the secret (on Azure through the vault's access policy the test unit set; on GCP because
  its runner loads that secret), so whether an import needs read actions beyond the plan
  role where it cannot is still open (docs/spikes/generate-config.md). Closed by an import
  of a resource with a sensitive attribute that the plan role alone may read.
- **The workspace end-to-end test on a cloud** (US5; recorded on 2026-11-25).
  `tests/e2e/workspace_test.go` (onboard, change, offboard; shared-bucket prefix scoping; a
  dependency on another workspace) runs on the development host with in-memory stores. On
  each cloud host the same guarantees are proven by the conformance suite
  (`TestWorkspaceBoundary`, and the shared-bucket checks of 2026-11-19 on GCP); onboarding
  and offboarding were done by hand in the quickstart runs of 2026-11-22 and 2026-11-26,
  and since 2026-11-26 the deploy test onboards and offboards a workspace on each host with
  both tools, not by that test. Reason: the test builds its platform in process. Closed by
  a variant that drives a deployed root.
- **The cloud interface contract rows that are IAM properties** (recorded on 2026-11-25).
  The contract suite (`internal/cloud/iface/contracttest`) runs in process against the
  in-memory fakes and, in integration, against the real services with the deployer's
  credentials; it can't show what an identity is refused. That a secret is readable only
  by the workspace identity assigned to it, that a runner identity is limited to its own
  prefix, and that a runner identity's federation yields only its own workspace's access
  are proven by the conformance suite on a live deployment (`TestRunnerIsolation`,
  `TestWorkspaceBoundary`, `TestCallersHaveNoDirectAccess`,
  `TestCrossCloudPlanIdentityIsReadOnly`), on both hosts. Nothing is open here; the entry
  records where the proof is.
- **A retention pass that deletes old records** (passes ran, with nothing old enough), and on
  GCP the scheduler alone finishing a run nobody read with no API instance alive.
- **Callers and limits**: a service caller reaching its concurrency cap (`max_concurrent`;
  its hourly quota was reached on both hosts on 2026-11-26, with the drift scheduler),
  Entra agent identities as service callers (one ran as a cloud agent), the refusal of
  overlapping shared-container prefixes on Azure, the audit record of every internal error,
  and the order "first-read record, then output". (The cap on stored refusals of a caller
  with no assignment ran on both hosts on 2026-11-23.)
- **Workspace settings**: third-party credentials other than the sample's planted secret,
  `extra_read_actions` (an allowlist, checked at plan time), and run time limits. (The
  plan-time warning for a credential mapped to a `TF_VAR_` name was shown on both hosts on
  2026-11-23.) The policy archive of FR-041 has
  run on both hosts: on Azure advisory and blocking on the minimal profile (2026-11-23) and
  advisory on the hardened profile (2026-11-24); on GCP blocking on the minimal profile
  (2026-11-23) and advisory on the hardened profile (2026-11-24). A blocking archive has
  not run on a hardened profile, and the starter policy built into the runner image has
  not run as blocking on a real deployment.
- **The unit listing of a recorded commit** that names only the workspace's own units (the
  real runs were before this fix).
- **Any cost read from a bill.** Every cost in the documentation is computed from list
  prices.

**Closed on 2026-11-26** (each was an entry above; the run is in
[docs/validation-azure.md](../../docs/validation-azure.md#run-of-2026-11-26-hardened-profile)
and [docs/validation-gcp.md](../../docs/validation-gcp.md#run-of-2026-11-26)):

- **A single full conformance run on a hardened profile with every attempt held** (SC-003;
  recorded on 2026-11-25). Azure: 450 attempts, 448 held, 1 documented exception, 1
  skipped, 0 violated, 0 inconclusive, in one run from one machine; the storage network
  test sent its requests through a proxy at an address outside every operator range. GCP:
  427 attempts, 413 held, 6 documented exceptions, 4 not testable, 4 skipped, 0 violated,
  0 inconclusive, with `admins = []`. Each host's full run before it found defects in the
  suite and, on GCP, in the permission drift check; all were fixed with tests.
- **The quickstart, section by section, on the Azure hardened profile** (recorded on
  2026-11-25). Sections 2 and 4 to 7 were walked, including drift by a developer, generate,
  every local MCP tool, the remote tools, and onboarding and removing a workspace. One step
  did not behave as the quickstart then said: for a caller with one workspace, a plan of a
  unit whose state is not onboarded is sent to that workspace and denied with
  `location_rule` (exit 3), not refused locally with `not_onboarded` (exit 5), as the
  README's CLI section describes; the quickstart now says so, and docs/decisions.md lists
  it among the known limits.
- **The MCP tools in full.** The local `drift_check`, `generate_config`, `check_source`,
  and `get_status` ran on Azure, and the local `drift_check` and `generate_config` on GCP;
  every local and remote tool has now run on both hosts.
- **The GCP warm runner at its default size** (1 vCPU and 1 GiB): the hardened deployment
  ran it, and the warm runner's conformance attempts held (22 held, 2 not testable).
- **A full Azure deployment with Agent ID on destroyed in one pass**: the deploy test with
  Terraform and `enable_agent_id = true` destroyed it in one `destroy`, with no blueprint or
  agent identity left. The Agent ID objects were also created with Terraform.
- **A sensitive attribute changed out of band, and a resource deleted out of band, in a
  drift check** (the refresh-only spike's items 2 and 3). On Azure a Key Vault secret's
  value and on GCP a service account's sensitive `description` were reported as
  `(sensitive value) -> (sensitive value)`, with neither value in any output; a deleted
  identity or service account was reported as deleted; state was unchanged. On GCP an
  object's sensitive content shows through its hashes, recorded as a known limit.
- **The scheduled drift caller example** (`examples/drift-scheduler`): the `azure` token
  source from a VM's managed identity and the `gcp` token source from a Cloud Run job each
  checked a recorded commit twice with no checkout and were refused by the hourly quota on
  the third check (exit 3).

**Amendments.** While the platform was built, the constitution and the frozen contracts were
changed by the session coordinating the work ([frozen-changes.md](frozen-changes.md)). Once
the repository is public, amendments to the constitution go through pull requests, as its
Governance section requires.

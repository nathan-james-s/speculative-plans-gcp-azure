# Operations

Day-to-day work for whoever runs a deployment: adding and removing workspaces, giving
runners third-party credentials and extra read access, building your own images, and
matching tool versions to your CI/CD. Everything here is a change to `terraform.tfvars`
followed by `apply`, or a rebuild of the images. Nothing is changed through the API.

This page assumes you have read the [README](../README.md) and deployed with
[deploy-azure.md](deploy-azure.md) or [deploy-gcp.md](deploy-gcp.md). "The root" below is the
Terraform/OpenTofu configuration you applied, `deploy/azure` or `deploy/gcp`, and
`terraform.tfvars` is the variables file in it. Before other people depend on the deployment,
read [deploy-production.md](deploy-production.md) next.

## Workspaces

A **workspace** is the unit of isolation: a set of state locations, exactly one read-only
plan identity (the cloud identity its plans run as), one runner job (the container job that
runs the plan), and (on Azure) one dispatch queue. Typically one team and one
environment. A state location belongs to exactly one workspace.

### Onboard a workspace

Add an entry to `workspaces` and apply. Nothing changes in the repositories that will be
planned: the CLI finds each unit's state location, asks the API which workspace owns it, and
the runner of that workspace checks it again.

```hcl
workspaces = {
  # ...existing workspaces...
  payments-prod = {
    state_locations = [
      # Azure host:
      { backend = "azurerm", account = "<state account>", container = "tfstate", prefix = "payments-prod/" },
      # GCP host:
      # { backend = "gcs", bucket = "<state bucket>", prefix = "payments-prod/" },
    ]
    read_scopes         = ["<subscription id or project id>"]
    developers          = ["entra:<object id>"]   # GCP: "google:<email>"
    run_timeout_minutes = 30
  }
}
```

What the apply creates for it:

| | Azure host | GCP host |
|---|---|---|
| Plan identity | User-assigned managed identity | Service account |
| Runner | Container Apps job `job-<workspace>` and queue `run-<workspace>` | Cloud Run job `<name>-ws-<workspace>` |
| State access | Storage Blob Data Reader on the container, with a path condition when there is a prefix | `roles/storage.objectViewer` on a managed folder for the prefix, or on the bucket |
| Read scopes | Reader on each subscription or resource group (a custom role without the actions that read platform data, where the scope contains the platform's resource group) | A custom role `<name>_rd_<workspace>` with control-plane read permissions in each project |
| Records | Workspace record and one assignment per caller | Same |

Rules the roots check at plan time:

- Names: lowercase letters, digits, and hyphens, 3 to 40 characters.
- At least one state location per workspace.
- No two locations overlap: in the same container or bucket, neither prefix may start with
  the other, and an empty prefix covers everything.
- On both hosts a prefix is empty or ends in `/`, with no leading `/` and no `..`.
- On Azure a location is `azurerm`, or `gcs` when `gcp_state` is set
  ([deploy/crosscloud](../deploy/crosscloud/README.md)). A state account is taken to be in
  the deployment's subscription unless the location names another subscription of the same
  tenant with `subscription_id`; the root then grants nothing for it, and that subscription's
  owner grants the read access ([State in other subscriptions or
  projects](deploy-production.md#state-in-other-subscriptions-or-projects); not yet run on a
  real deployment). On GCP a location is `gcs`, or `azurerm` when `azure_state` is set
  ([State in Azure](deploy-gcp.md#state-in-azure)).
- Principals are lowercase: `entra:<object id>` on Azure; `google:<email>` on GCP. One
  assignment per principal and workspace.
- `run_timeout_minutes` is a whole number from 5 to 120.

Check with the developer: `iac whoami` lists their workspaces and operations. A location
that is not registered to any workspace makes the CLI say "not onboarded"; the runner then
denies the run with check `location_rule`.

**Shared containers and buckets.** A prefix lets several workspaces share one container or
bucket, each reading only its own keys. End each prefix with `/` (both roots require it: a
prefix like `team` would also cover `team-b/`). A prefix was used in both real end-to-end
checks. On Azure the path condition also allows list requests whose prefix is inside the
location, because `tofu init` lists blobs; the root and each workspace module refuse
overlapping locations at plan time, and `workspace_identities.<name>.state_access` shows each
grant and its condition. That overlap refusal is validated offline only
(`modules/azure-workspace/tests/shared_container.tftest.hcl`). On GCP the bucket needs
uniform bucket-level access, and the root refuses overlapping locations at plan time.

### Callers

| Caller | Declared in | Operations |
|---|---|---|
| Developer | `workspaces.<name>.developers` | `plan`, `drift`, `generate` |
| Local AI agent | Nothing extra: a developer's agent, recorded as `local_agent` | Same as the developer |
| Cloud agent (GitHub Actions) | `trusted_github_repositories`, by GitHub's numeric owner and repository IDs | `plan` and/or `drift` only |
| Service caller (a non-human identity, such as a scheduled job's) | `service_callers`, with `runs_per_hour` and `max_concurrent` | `plan` and/or `drift` only |
| Entra agent identity (Azure host) | `service_callers` as `entra:agent:<client id>`, with a quota; recorded as a cloud agent | `plan` and/or `drift` only |
| Admin | `admins` | Sees every run |

A caller other than an admin sees only the runs it started, and only while it is still
assigned to the run's workspace: removed from a workspace, it gets 404 for its runs there by
every route and remote tool, and an event stream it has open closes within 30 seconds.

`plan`, `drift` and `generate` run. A drift check runs on a commit of the remote repository's
default branch, never on a working tree. `iac drift` in a checkout fetches the default branch,
uploads its latest commit, and the API records that commit for each workspace it checks, with
its uploader and time. Anyone with `drift` in the workspace, a service or cloud agent with no
checkout included, can then check the workspace's latest recorded commit, or one named by
revision; every result names the commit and who uploaded it. Without a checkout, start the
check through the API (`POST /v1/runs` with no bundle) or `start_full_drift` on `/mcp`:
`iac drift --revision SHA` finds the units in the working tree, so it needs a checkout,
while `iac units --revision SHA` does not. That listing shows only the workspace's own
units: `iac drift` resolves the workspace of every unit in the commit it uploads (one
Terragrunt render per unit, four at a time) and sends those of the workspace it checks;
`--no-unit-list` skips this on a large repository, and then only checked units are listed.
Drift checks (refresh-only, full, and by revision)
have run on real deployments of both hosts, including a service caller with no checkout
([validation-azure.md](validation-azure.md#cli-operations-against-the-sample-estate),
[validation-gcp.md](validation-gcp.md#plans-drift-checks-units-generate)).

**Keep the recorded commit current.** The platform does not watch repositories. A workspace's
latest recorded commit is as old as the last `iac drift` run from a checkout, so commits
pushed since are not checked. Run `iac drift` on a schedule in a job that has a checkout (a
nightly GitHub Actions workflow on the default branch, for example), or after each merge. A
result from a recorded commit says how old it is, and calls it stale after a day. The latest
only moves to a commit with a later commit time, so an old branch uploaded by mistake can't
replace it. Each workspace is assumed to take its code from one repository. A GitHub Actions
job may upload only the commit the workflow runs on (its token's `sha`); any other upload is
refused. Its upload is recorded only when the workflow runs on a branch (its token's `ref` is
`refs/heads/...`) for an event other than a pull request's; a pull request's or a tag's run
checks the uploaded commit without recording it. `iac drift` uploads the default branch's
latest commit, which a `pull_request` event's token never names, so it is refused in a
`pull_request` workflow: run it from a workflow on the default branch.
How each caller gets its token is in the deploy guides
([Azure](deploy-azure.md#callers), [GCP](deploy-gcp.md#callers)). Agents that can't run `iac`
can follow runs through the API's `/mcp` endpoint ([mcp.md](mcp.md)).

**Run slots.** `rate_limits` sets four limits:

| Setting | Default | Meaning |
|---|---|---|
| `requests_per_minute` | 120 | Per caller, across workspaces. |
| `max_concurrent_runs` | 10 | Unfinished runs per caller, across workspaces. |
| `workspace_max_concurrent_runs` | 10 (at most 100) | On Azure, each runner job's maximum concurrent executions. On GCP only checked: each run is its own execution, and Cloud Run's regional job quotas apply. |
| `service_max_concurrent_per_workspace` | 3 | Unfinished service-caller runs in one workspace, across all its service callers. Must be below `workspace_max_concurrent_runs`, so scheduled load cannot take every runner slot from interactive callers. |

Each service caller also has its own `runs_per_hour` and `max_concurrent`.

The roots write cloud-agent and service-caller assignments and their offline tests check
them. Service callers have called real deployments of both hosts, and on 2026-11-26 one was
refused by its hourly quota on each host; none has reached its concurrency cap there. An
Entra agent identity has called a real Azure deployment, and a real GitHub Actions job has
called a deployment of each host as a cloud agent
([status.md](status.md#run-on-real-deployments-of-both-hosts)).

### Offboard a workspace

Remove its entry and apply. The identity, its role assignments, the runner job, the queue
(Azure), and its workspace and assignment records are deleted. Requests that name it are
refused, and units whose state is in its locations are no longer onboarded. Run records,
audit records, and run output already written stay until retention deletes them. On GCP the
managed folders the root created in your state bucket are removed; the objects in them stay.

If the workspace had state in the other cloud (`gcp_state` on an Azure host, `azure_state` on
a GCP host), the host's apply does not remove what the cross-cloud root created for it there.
After the host's apply, export `crosscloud_inputs` again and apply the cross-cloud root with
it ([deploy/crosscloud](../deploy/crosscloud/README.md)); until you do, the workspace's
identity in the other cloud keeps its read access to that state and its read scopes. In the
same change, remove the workspace's entries from the cross-cloud root's `read_scopes` and
`extra_read_actions` inputs: they may name only workspaces in `crosscloud_inputs`, so the
cross-cloud root's plan is refused while they still name it.

## Third-party credentials

Some providers need credentials of their own, for example a SaaS provider's read-only API
key. The platform holds those in its secret store and gives each runner only the ones mapped
to its workspace.

```hcl
workspaces = {
  payments-dev = {
    # ...
    third_party_credentials = {
      MONGODB_ATLAS_PUBLIC_KEY  = "atlas-readonly-public"   # ENV_VAR_NAME = secret name
      MONGODB_ATLAS_PRIVATE_KEY = "atlas-readonly-private"
    }
  }
}
```

How it works:

1. The apply creates each secret as an empty container (GCP) or with the placeholder value
   `unset` (Azure). Terraform never sets or reads the real value, so the deployment's state
   holds nothing sensitive.
2. You add the value:
   - Azure: `az keyvault secret set --vault-name <vault> --name <secret name> --file <path>`.
     You need a data-plane role such as Key Vault Secrets Officer on the vault; see
     [deploy-azure.md](deploy-azure.md#after-apply).
   - GCP: `gcloud secrets versions add <secret id> --data-file=<path>`.
3. The workspace's identity can read exactly those secrets (Key Vault Secrets User per
   secret on Azure, `roles/secretmanager.secretAccessor` per secret on GCP).
4. At run time the runner loads them after the location rule has passed, adds every value to
   its scrub set, and passes each to OpenTofu and Terragrunt as the named environment
   variable.

Because provider blocks may not set credentials (the source check denies it), the provider
must read its credentials from environment variables. Prefer that: map the credential to the
provider's own environment variable, not to a `TF_VAR_` name, whenever the provider has one.
To feed an input variable instead, map
`TF_VAR_<name>`, where `<name>` is the variable's name in any case (for example
`TF_VAR_db_password`). Other names must be UPPER_CASE.

Both roots warn at plan time (the check `third_party_credentials_as_tf_var` in `deploy/azure`,
`tf_var_credentials` in `deploy/gcp`) for each credential mapped to a `TF_VAR_` name, naming
the workspace and the variable (and, on Azure, the secret): any
developer of that workspace can read such a value in plan output, because the code they
submit can copy the variable into an output or a resource argument, transformed so that
redaction no longer recognizes it. A provider's own environment variable can't be read from
HCL.

Both roots refuse at plan time exactly the names the runner refuses
(`internal/runner/lockdown.go`, `ForbiddenCredential`), and the runner refuses them again:

- Names that change how the tools run: `HOME`, `PATH`, `TMPDIR`, `SHELL`, `ENV`, `BASH_ENV`,
  `NO_COLOR`, `CHECKPOINT_DISABLE`, `TF_CLI_CONFIG_FILE`, `TERRAFORM_CONFIG`, `TF_DATA_DIR`,
  `TF_REATTACH_PROVIDERS`, `TF_WORKSPACE`, `TF_IN_AUTOMATION`, `TF_INPUT`,
  `TF_REGISTRY_DISCOVERY_RETRY`, `TF_REGISTRY_CLIENT_TIMEOUT`, `TF_PROVIDER_DOWNLOAD_RETRY`,
  the proxy variables (`HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY`), and anything starting with
  `TF_CLI_ARGS`, `TF_LOG`, `TF_PLUGIN`, `TG_`, `TERRAGRUNT_`, `GIT_`, `GITLEAKS_`,
  `CONFTEST_`, `LD_`, `DYLD_`, or `SSL_CERT_`.
- Names that configure cloud authentication, in any case: anything starting with `ARM_`,
  `AZURE_`, `MSI_`, `IMDS_`, `IDENTITY_`, `GOOGLE_`, `GCLOUD_`, `CLOUDSDK_`, `GCE_`, `AWS_`,
  `ACTIONS_ID_TOKEN_`, or `SYSTEM_OIDC`, and `SYSTEM_ACCESSTOKEN`. Only the platform's own
  federation sets these: they hold a cloud key or token, or say where a provider finds one
  (a managed identity or metadata endpoint, a CI token request), and a run's cloud identity
  is always its workspace's plan identity.

A provider that needs credentials is usually not in the runner image's mirror. Add it there
and to `catalog.providers`; see [Custom images](#custom-images).

Mapping the same secret to several workspaces is allowed. Those workspaces then share that
credential, which is a reduction in isolation you choose.

## Extra read actions

A plan refreshes every resource it manages, so the plan identity needs read access to them.
By default it gets only control-plane reads. `extra_read_actions` adds read permissions for
one workspace, off by default. It is a strict allowlist, one rule shared by the roots (which
refuse anything else at plan time) and the permission drift check, kept in
[`modules/read-actions/rules.json`](../modules/read-actions/rules.json). The actions are
granted only in the workspace's `read_scopes`, so every root, the cross-cloud roots
included, refuses `extra_read_actions` for a workspace with no `read_scopes` rather than
dropping them.

**Azure.** Only control-plane actions ending in `/read`, with no wildcards, and no list action
at all: every list action the azurerm provider uses for refresh returns a key, a SAS, or
settings that can hold one, and a storage key can write state. Reader already grants `*/read`
on the read scopes, so on Azure an entry adds nothing today. A resource whose refresh needs a
key (a storage account's access keys, for example) shows those attributes changing to `null`
([spikes/azure-readonly-plan.md](spikes/azure-readonly-plan.md)); that can't be opted out of.

**GCP.** A permission name `service.resource.verb` with the verb exactly `get`, `list`, or
`getIamPolicy`, added to the workspace's custom plan-reader role in each read scope, and not
under a refused prefix: objects (`storage.objects.`), Firestore and Datastore, Cloud Run
executions and tasks, log entries, secret versions, token minting, Kubernetes secrets, and
services whose `get` returns keys or user records. The base list is `base_read_permissions` in
[`deploy/gcp/main.tf`](../deploy/gcp/main.tf); add the `get` permissions of resource types it
does not cover.

```hcl
extra_read_actions = ["cloudsql.instances.get"]
```

Add only what a plan needs.

## Custom images

Build your own images when you need a provider or version that is not in the mirror, or
different tool versions. Your own plan policy needs no image of its own: see
[The plan policy](#the-plan-policy). Until a release is published
([releases.md](releases.md)), everyone builds their own.

### Providers

Runners install providers only from a filesystem mirror inside the runner image. Edit
[`images/runner/providers.hcl`](../images/runner/providers.hcl) (exact versions), then keep
the deployment's `catalog.providers` in step: a provider in the catalog but not the mirror
fails `init`, and one in the mirror but not the catalog is denied by the source check.
`tests/consistency/catalog_test.go` checks that both roots' default catalog matches the
mirror file.

Units must use exactly the mirrored versions. The mirror has one version of each provider
(listed in `providers.hcl`), so a unit whose version constraint excludes that version fails
`init`.

Each provider package is pinned by SHA-256 in
[`images/runner/providers.lock.hcl`](../images/runner/providers.lock.hcl), an OpenTofu lock
file for `linux_amd64` and `linux_arm64`. The image build mirrors the providers with
[`images/runner/mirror.sh`](../images/runner/mirror.sh), which fails if a package's hash is
not pinned there. When you change `providers.hcl`, refresh the lock file as the top of
`mirror.sh` shows, review the diff, and commit both files;
`tests/consistency/images_test.go` fails while the two disagree.

### The plan policy

The runner evaluates [`policies/plan/plan.rego`](../policies/plan/plan.rego) with conftest on
each unit's plan data, after the plan and before redaction. The starter policy denies the
destruction of a list of protected resource types and warns on every other destroy. The
result is shown with the plan; by default a `fail` is reported, not enforced.

On both hosts, `plan_policy_bundle = { blocking = true }` makes a failing policy deny the
run (check `plan_policy`, CLI exit 3). Policy messages are shown to the caller after
redaction; quote addresses and types in them, never attribute values.

There are two ways to use your own policy:

- **A policy archive (no image to build).** Put your `.rego` files in a directory, test
  them (`conftest verify --policy <dir>`), and pack them:

  ```bash
  COPYFILE_DISABLE=1 tar -czf plan-policy.tar.gz -C my-policy .
  sha256sum plan-policy.tar.gz       # shasum -a 256 on macOS
  ```

  Then set, on either host:

  ```hcl
  plan_policy_bundle = {
    source   = "archive"
    archive  = { path = "plan-policy.tar.gz", sha256 = "<the 64 hex digits>" }
    blocking = true
  }
  ```

  The root refuses an unknown `source`, an archive without `path` or `sha256`, a
  `sha256` that is not 64 lowercase hex digits, and a file that is missing or doesn't
  match it. It uploads the archive to platform storage as `policy/plan-policy.tar.gz`,
  outside every workspace's prefix and outside the retention rule, and grants each
  workspace's runner identity a read of exactly that object: no listing, no write. Each
  runner gets the key and the SHA-256 in its environment (`SPECPLAN_PLAN_POLICY_ARCHIVE`,
  `SPECPLAN_PLAN_POLICY_ARCHIVE_SHA256`). To change the policy, build a new archive, set
  its new digest, and apply: the object is replaced, and every runner gets the new
  digest. Runs that start while the apply is between the two may find the old digest
  and the new object (or the other way round) and are handled as a mismatch, below.

  Before every run, before it reads the request or starts any tool, the runner
  downloads the archive with its own identity, refuses it if it is larger than 16 MiB,
  and checks its SHA-256 against the one the deployment set. Only then does it unpack it,
  into its own working directory, with the same rules as a submitted bundle: clean
  relative names that stay inside the directory, no links or devices, at most 1 MiB per
  file, 64 MiB in all, and 20,000 entries. Only directories and `.rego` files are
  accepted (a pax global header, which `git archive` writes, is skipped); anything else,
  including the `._*` files macOS `tar` adds without `COPYFILE_DISABLE=1`, makes the
  archive unusable. The archive is evaluated instead of the policy in the image, never
  in addition to it: copy the starter rules in if you want them too. The unpacked files
  belong to the runner's own user; the tools, which run as another user, can read them
  but not change them.

  When the archive can't be used (missing, unreadable, too large, a digest mismatch, a
  refused entry, or no policy file that isn't a `_test.rego`), a blocking deployment
  fails the run before anything else happens, with a note that names the kind of
  problem; an advisory one plans as usual, writes a log line (`plan policy skipped: the
  policy archive can't be used`, with the detail), and reports the policy as `warn` with
  a `skipped:` message. The caller sees only the kind of problem; the runner's log has
  the detail (for a mismatch, the digest it found).

- **Your own runner image.** Edit [`policies/plan/`](../policies/plan/), run
  `make policy-test`, and rebuild the runner image (the policy is copied into it), with
  `source = "starter"`.

A blocking policy is tested in `internal/runner/gates_test.go`; the archive's fetch,
digest check, unpack limits, and both blocking settings in
`internal/runner/policyarchive_test.go`; a custom policy archive evaluated by the real
conftest, denying a resource type, in `tests/e2e/policy_archive_test.go`; and both roots'
offline tests check the upload, the one-object grant, the settings that reach every
runner, and the refusals. On a real GCP deployment a blocking policy archive denied a
run, a replaced object failed the next run on its digest, a new archive applied the way
this section says replaced the object in place, and the runner identity could read that
one object and nothing beside it
([validation-gcp.md](validation-gcp.md#the-plan-policy-archive)). On a real Azure
deployment an archive was evaluated advisory (the plan succeeded and showed the rule's
`fail`) and blocking (the same plan denied, check `plan_policy`), and the runner identity
could read that one object and nothing beside it
([validation-azure.md](validation-azure.md#the-custom-plan-policy)).

### Build and push

```bash
make images REGISTRY=<registry>/<path> TAG=<tag>
docker push <registry>/<path>/planapi:<tag>
docker push <registry>/<path>/runner:<tag>
```

`make images` builds both images for `linux/amd64`. Set `images` in `terraform.tfvars` to
the pushed digests (`<registry>/<path>/runner@sha256:<digest>`); the roots refuse tags. Host
specifics: [Azure](deploy-azure.md#images), [GCP](deploy-gcp.md#images).

If you publish your images to a public registry instead, `image_mirror = true` makes the
root create a registry in your account that caches them by digest (Azure: a container
registry with cache rules, about 5.07 USD a month; GCP: Artifact Registry remote
repositories, no fixed charge). On Azure it is the alternative to `image_registry`, which
points at a registry you push to yourself. Validated offline only; see the deploy guides.

`make runner-smoke` builds a smoke variant of the runner image and plans a sample unit inside
it with no network; it also builds the Plan API image and checks the licence texts in both
(see [Tool versions](#tool-versions)).

## Tool versions

All tool versions are set in one file, [`versions.env`](../versions.env): OpenTofu,
Terragrunt, conftest, gitleaks, Go, the base images (by digest), and the build and lint tools.
The Makefile, CI, and the image build read it. It also records the SHA-256 of the linux/amd64
and linux/arm64 downloads of OpenTofu, Terragrunt, conftest, and gitleaks. CI checks the
amd64 ones when it installs the tools (`make ci-tools`), and the runner image build checks
the one for its platform; both also compare it with the checksum file published with the
release, so an asset replaced after you pinned it fails the build. When you change one of
those versions, change its `*_SHA256_LINUX_AMD64` and `*_SHA256_LINUX_ARM64` lines too, from
that checksum file. Plans should use the same OpenTofu and Terragrunt versions as your
CI/CD, so a speculative plan matches what your pipeline would produce.

For OpenTofu and Terragrunt, `make bump-tools` does this for you. It finds the newest patch
release of the minor version each is pinned at and rewrites the version, both checksums, and
for Terragrunt the licence checksum, from the files published with the release:

```bash
make bump-tools                       # newest patch of the pinned minor versions
make bump-tools BUMP_FLAGS=--latest   # newest stable release of all, a new minor included
make bump-tools BUMP_FLAGS=--check    # change nothing; fail when a pin is behind
```

It changes `versions.env` only. Run the tests before you build images from it
(`SPECPLAN_REQUIRE_TOOLS=1 go test -race ./...` with the new versions on your `PATH`, and
`make runner-smoke`): a tool release can change behaviour the source check and the runner
rely on, and the tests that run the real tools are what shows it. A weekly workflow
(`.github/workflows/tool-versions.yml`) runs the check and fails, changing nothing, when a
newer patch release is published; it also runs the tests once with the newest stable
releases of all, so you know whether an update is safe before you take it.

The `iac` command runs Terragrunt on the caller's own machine to find a unit's state
location, with whatever version is installed there. The versions in `versions.env` are the
ones the tests run; the weekly workflow is how a newer release that breaks the command is
noticed. When that local step fails, `iac` reports Terragrunt's failure for the unit.

Both images carry the licence texts of what they contain, in `/usr/share/licenses/specplan`:
this repository's `LICENSE` and `NOTICE`, the Go standard library's licence (`go/`), the
licence files of every Go module linked into the binary (`go-modules/`, listed in
`go-modules.txt`), and in the runner image those of OpenTofu, Terragrunt, conftest, and
gitleaks (`tools/`); git's is Debian's `/usr/share/doc/git/copyright`. OpenTofu's, conftest's,
and gitleaks' come from the release archives checked above. Terragrunt's release is a bare
binary, so the build fetches `LICENSE.txt` from its repository at the version's tag and
checks it against `TERRAGRUNT_LICENSE_SHA256`; when you change `TERRAGRUNT_VERSION` by hand,
check that file at the new tag and update the pin if it changed (`make bump-tools` updates
it, so read the diff: a changed pin means the licence text changed). The build fails if any licence
file is missing, and `make runner-smoke` checks them in both built images.

To change a version, edit `versions.env` in your copy of the repository and rebuild:

```bash
# versions.env
OPENTOFU_VERSION=<your CI's version>
TERRAGRUNT_VERSION=<your CI's version>
```

```bash
make images REGISTRY=<registry>/<path> TAG=<tag>
```

For a one-off build, Make also takes the variables on the command line:
`make images OPENTOFU_VERSION=<version> OPENTOFU_SHA256_LINUX_AMD64=<sha256> REGISTRY=… TAG=…`.
The image build checks each download against its SHA-256 from `versions.env` and against
the checksum file published with that release, and fails when either differs or the pin
for its platform is missing. OpenTofu is the planning
engine; running plans with the Terraform binary is not supported (Terraform is supported
for deploying the platform itself).

The base images are pinned by digest, so they don't change under you, and they don't take
security fixes either. A weekly workflow (`.github/workflows/base-images.yml`) compares each
pinned digest with the digest its tag points at now and fails, changing nothing, when a tag has
moved; update the digest in `versions.env` in a pull request.

## Sweeps

The API keeps its records current itself; the runner never writes one. A **sweep**:

- finishes runs nobody reads: it applies each unfinished run's final status (or times it out
  past its deadline) and writes the run's end to the audit trail, so a run started by a
  caller that never asks again is still finished and audited;
- writes the end of a run again when an instance stopped between finishing it and auditing it;
- runs a retention pass (below), at most once an hour across all instances.

Each API instance sweeps every minute while it is running. Both hosts scale the API to zero,
so the deployment also creates a **scheduled trigger** that calls `POST /internal/sweep` every
15 minutes: on GCP a Cloud Scheduler job `<name>-sweep` signing in as a service account of its
own with no role; on Azure a Consumption Logic App signing in with its managed identity
`id-<name>-sweep`, which holds only the API's caller app role. The API lets that identity
start a sweep and nothing else: it is the API's `SPECPLAN_SWEEP_PRINCIPALS`, set by the root,
and has no workspace assignment. Admins may call it too, with their own token as `TOKEN` (on GCP, `gcloud auth print-identity-token`):

```sh
curl -sS -X POST -H "Authorization: Bearer $TOKEN" "$API_URL/internal/sweep"
```

The answer is a report (`checked`, `finalized`, `reaudited`, `errors`, and `pruned` when a
retention pass ran). Every sweep through `/internal/sweep` is audited with action `sweep`;
anyone else is refused (403) and audited. The route is not part of the API contract.

The trigger has run on real deployments of both hosts: every call was answered 200, and its
identity was refused runs, units, and `/mcp`. On Azure it finished a run nobody read while the
API had no instance running. On GCP that case did not arise: an API instance was still
running when each unread run ended (the one that took the start request, or one a rollout
started) and finished it itself
([validation-azure.md](validation-azure.md#the-scheduled-sweep),
[validation-gcp.md](validation-gcp.md#the-scheduled-sweep)).

## Retention

Two settings, both enforced in two places:

| Setting | Records (the API's retention pass) | Elsewhere |
|---|---|---|
| `retention.output_days` (default 30) | Finished runs, with their index entries, markers, and drift commit; bundle records (counted from the latest announcement); possession records, result-read markers, and old dedupe keys; a workspace's recorded commits other than its latest | A lifecycle rule on platform storage deletes run inputs, run output, and uploaded content after that many days |
| `retention.audit_days` (default 365, 30 to 730) | Audit records, by each record's own time | The deployment's copy of the audit log lines: the audit Log Analytics workspace `log-<name>-audit` on Azure, a log bucket of its own on GCP |

On Azure, platform storage keeps deleted blobs and containers for 7 days (soft delete), so
run inputs, run output, and uploads stay recoverable for 7 days after the lifecycle rule
deletes them, by an identity with a data role that may undelete blobs on the `platform`
container; runners can't
([decisions.md](decisions.md#azure-run-output-stays-recoverable-7-days-past-retention)).

A run that is not finished is never deleted; the pass brings it up to date and a later pass
deletes it. A workspace's **latest** recorded commit is never deleted. Its files can expire,
though: then a drift check of it answers that the files are no longer stored and must be
uploaded again with `iac drift`, which a scheduled `iac drift` does. Zero days turns a
setting's pruning off. A pass deletes at most a bounded number of records of each kind, so a
large backlog is cleared over several passes.

Retention passes have run on real deployments of both hosts without error, but nothing was
old enough to delete there yet. The record store's delete and scan are tested against the
live stores by the integration tests (`internal/cloud/azure`, `internal/cloud/gcp`).

## Logs

| Source | What it logs |
|---|---|
| Plan API | One `request` line per call (method, path, principal, status, duration), `audit` lines, and authentication failures with a reason. Never tokens or bundle content. |
| Runner | `run started`; one line per gate with its name, result, and duration, and the check for a denial (`static_check` is the gate that runs `tofu validate` on every unit before any credential is loaded); `run finished` with status, exit code, and policy result. No bundle content, unit names, values, credentials, state, or tool output. |
| Platform storage, the record store, and secrets | Access logs: diagnostic settings to Log Analytics on Azure, Data Access audit logs on GCP (Cloud Storage, Firestore, Secret Manager). |

A unit that fails after its static check is shown to its caller as one line saying the
details are withheld ([decisions.md](decisions.md#a-failed-plan-shows-only-its-static-errors)).
Those details are not kept anywhere, in the logs or elsewhere: the runner logs no tool output,
because a failed plan's errors can quote secret values. To see them, run the same plan
yourself with the workspace's access: the code the caller sent (`iac` uploads the working
tree, so ask for the commit or the files), the workspace's read identity, and its mapped
credentials, with `tofu plan -lock=false` or `terragrunt run -- plan -lock=false`. That
reads the workspace's state and secrets, so it is an admin's task; do not pass the output
back to the caller unread.

Refusals the record store holds only as a count (see
[decisions.md](decisions.md#which-requests-are-audited)) are still each a log line: an
unauthenticated one has `refused_unauthenticated: true` and `audit_stored`; one of a signed-in
caller with no assignment beyond its 20 an hour is a warning, "refusal of a caller with no
assignment not stored one by one", with the principal and the check. Their counts reach the
audit trail as summary records with `suppressed`, the number not stored one by one. Every
response with status 500 to a signed-in caller has an `audit` line with the decision
`internal`.

The per-address limit before authentication keys on the client address that the API's front
end appends to `X-Forwarded-For`; the API's `SPECPLAN_TRUSTED_PROXY_HOPS` says how many
entries from the right that is, and the roots set it for the host's front end. If you put
another proxy in front of the API that appends to the header, raise it by one for each, or
every client behind it shares one limit
([decisions.md](decisions.md#the-client-address-comes-from-a-set-number-of-proxy-hops)).

On Azure the environment's logs go to the platform workspace `log-<name>` (capped by
`log_daily_cap_gb`) and to the audit workspace `log-<name>-audit`, whose transformation keeps
only the API's `"audit": true` lines, capped separately by `audit_log_daily_cap_gb` and kept
`retention.audit_days`, so a flood of other logs can't stop audit logging. On GCP everything is
in Cloud Logging for the project; a sink copies the audit lines to their own log bucket, kept
`retention.audit_days`; Cloud Run's request logs of the API (below status 500) are kept out of
the default bucket (`exclude_api_request_logs`, on by default), because anyone can make the API
log a request and the API writes its own line for each; runner connections are recorded in
the subnet's VPC Flow Logs, denied attempts included (on a real deployment they appeared as
`reporter: SRC` records with no bytes and no `DEST` record; see
[deploy-gcp.md](deploy-gcp.md#egress-on-the-minimal-profile)); the firewall's deny rule
itself is not logged, because firewall rules logging does not support Direct VPC egress.
Cloud Logging has no ingestion cap a project can set.

On Azure a line can be queried in Log Analytics only 3 to 8 minutes after it is written, so
allow for that before concluding that a recent request was not logged.

## Try it without a cloud

`make dev-sample` runs the Plan API on your machine with in-memory stores and the local
sample estate (`examples/sample-estate/local/`), and runs dispatched runs in the same process
with the real runner pipeline and the OpenTofu, Terragrunt, conftest, and gitleaks on your
`PATH`. It accepts any `<kind>:<value>` bearer token as that principal, so it is for
development only. See the [README](../README.md#try-it-locally-in-five-minutes).

`make e2e-local` runs the local end-to-end suite, which plants a secret and checks that no
form of it reaches a caller.

## Tests

These run on your machine and, on every pull request, in CI. None needs a cloud account.

- `make test`: the unit tests and the local end-to-end suite. The first time, it builds a
  small provider mirror under `bin/` (`make provider-mirror`, which downloads
  `hashicorp/random` and checks it against `images/runner/providers.lock.hcl`, and
  `hashicorp/tfcoremock`, checked against `images/runner/test-providers.lock.hcl`), so the
  tests that plan with a real provider run instead of skipping. `hashicorp/tfcoremock` is
  HashiCorp's mock provider: it lets the configuration-generation test import a resource
  with a settable sensitive attribute without a cloud account. It is only in the tests'
  mirror, never in the runner image or the approved catalog. Tests that need OpenTofu,
  Terragrunt, conftest, or gitleaks skip when one is missing; `SPECPLAN_REQUIRE_TOOLS=1`
  makes that a failure, as CI does.
- `make test-root`: the check that the runner starts untrusted tools as the tool user and
  never as root. It needs root, so it runs in a root container (Docker).
- `make lint`, `make policy-test`, `make tf-validate` (every Terraform root, with OpenTofu
  and Terraform), and `make tf-test` (the roots' and modules' offline tests, mocked providers).
- `make runner-smoke`: builds the runner image, checking every download against its pin, and
  plans a sample unit inside it with no network. CI also builds the Plan API image.

The live suites are not run by CI: the conformance suite (`make conformance-azure`,
`make conformance-gcp`; see [tests/conformance/README.md](../tests/conformance/README.md))
and the deploy tests (`make e2e-gcp`, and `tests/e2e/deploy_azure_test.go`). They are run by
hand before a release, because they need a real subscription or project with a deployer
that holds Owner on it, and because they cost money: they deploy the platform and the
sample estate and leave them up while they run. Their results are recorded in
[validation.md](validation.md).

## Planned

- A per-workspace module source allowlist. Both roots refuse
  `workspaces.*.module_source_allowlist`; use `catalog.module_sources`.

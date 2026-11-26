# Spike: Azure managed identity to GCP from a Container Apps job

This page is a dated record of an experiment run while the platform was being designed, kept
as the evidence behind a design decision. It is for readers who want to check that evidence;
you do not need it to deploy or operate the platform. It describes the code, names, and
defaults of its date, which may have changed since: current behaviour is in
[decisions.md](../decisions.md) and the deployment guides.

Date: 2026-11-21. Accounts: a test Azure subscription (region `eastus`) and an
organization-less GCP project, both used only for this project. Tools: OpenTofu 1.13.9,
`hashicorp/azurerm` 5.14.0, `hashicorp/azuread` 3.x, `hashicorp/google` 7.x, and in the job
the runner image's tools (OpenTofu 1.13.9 with the `google` provider from its mirror) plus
`curl` and `jq`.

Research items tested: [Azure host reading GCP](../../specs/001-speculative-plan-platform/research.md#r25-azure-host-reading-gcp) (an Azure managed identity reaches GCP through a workload identity
pool: the issuer string, the audience, a URL-sourced credential file) and [identity hardening](../../specs/001-speculative-plan-platform/research.md#r31-identity-hardening) (the audience
restricted to runner identities with an app role and assignment required, FR-057).

## What was run

One OpenTofu root created, and later destroyed:

- **Azure**: a Container Apps environment (Consumption profile) with a Log Analytics
  workspace; a manually triggered job running two user-assigned managed identities, `runner`
  and `other`; an **audience application** owned by the deployer, with the ID URI
  `api://<tenant>/<name>`, one `Application` app role `runner`, no secret or certificate, and
  a service principal with **assignment required**; the `runner` role assigned to the
  `runner` identity only.
- **GCP**: the IAM, IAM Credentials, and STS APIs; a workload identity pool with four OIDC
  providers, all mapping `google.subject = assertion.sub`:

  | Provider | Issuer | Allowed audience | Condition |
  |---|---|---|---|
  | `entra-slash` | `https://sts.windows.net/<tenant>/` | the audience application's ID URI | none |
  | `entra-noslash` | `https://sts.windows.net/<tenant>` | the same | none |
  | `entra-role` | `https://sts.windows.net/<tenant>/` | the same | `'runner' in assertion.roles` |
  | `entra-xchg` | `https://login.microsoftonline.com/<tenant>/v2.0` | `api://AzureADTokenExchange` and its application ID | none |

  A read-only service account whose only impersonator is
  `principal://iam.googleapis.com/projects/<number>/locations/global/workloadIdentityPools/<pool>/subject/<runner principal ID>`
  (`roles/iam.workloadIdentityUser`); a bucket with uniform access holding a real state file
  at `spike/a2g/default.tfstate` and `other/default.tfstate`; a managed folder `spike/` on
  which the service account has `roles/storage.objectViewer`, and nothing else.

The job's script asked the container's identity endpoint (`IDENTITY_ENDPOINT` with
`X-IDENTITY-HEADER`) for tokens, exchanged them at Google's STS, impersonated the service
account, used the result against Cloud Storage, and ran OpenTofu with the `gcs` backend and
`google` provider. It printed only claim names, booleans, and status codes.

**Container Apps logging.** The first run's output lines arrived in Log Analytics out of
order and late, and a job's first seconds of output were not always there; the script then
buffered its output and printed it at the end. The environment also sat in `Waiting` for
16 minutes before it was created (2 minutes in earlier runs).

## Results (measured)

### Entra tokens from the job

| Request (identity endpoint, `api-version=2019-08-01`) | Result |
|---|---|
| `runner`, resource = the audience's ID URI | token: `iss` **`https://sts.windows.net/<tenant>/`** (v1, trailing slash), `aud` the ID URI as requested, `sub` = `oid` = the identity's principal ID, `roles = ["runner"]`, lifetime 24 h |
| `runner`, resource = the audience's application ID | token: the same, with `aud` the application ID |
| `other` (not assigned), resource = the ID URI | **refused**: `AADSTS501051` "is not assigned to a role for the application" |
| `runner`, resource = `api://AzureADTokenExchange` (no application of ours) | token: `iss` `https://login.microsoftonline.com/<tenant>/v2.0`, `aud` the exchange application's ID, no `roles` |
| `other`, resource = `api://AzureADTokenExchange` | **token issued**: any identity in the tenant gets one |

### Google STS

| Exchange | Result |
|---|---|
| `runner`'s audience token at `entra-slash` | **200** |
| the same at `entra-noslash` | **200**: Google accepts the issuer with or without the trailing slash |
| the same at `entra-role` | **200**: `roles` is a list Google's condition can test |
| `runner`'s `api://AzureADTokenExchange` token at `entra-xchg` | **200** |
| the `api://AzureADTokenExchange` token at `entra-slash` | **400** `invalid_grant`: the issuer does not match |

### Impersonation and Cloud Storage

| Request | Result |
|---|---|
| `generateAccessToken` for the service account with the federated token | **200**, one-hour token |
| Read `spike/a2g/default.tfstate` | **200** |
| Read `other/default.tfstate` | **403** |
| List with prefix `spike/a2g/` | **200** |
| List with prefix `other/` | **403** |
| Create `spike/a2g/default.tflock` (a state lock) | **403** |

### OpenTofu with a URL-sourced credential file

A credential file of type `external_account`: `audience` the provider's full name,
`subject_token_type` JWT, `token_url` `https://sts.googleapis.com/v1/token`,
`service_account_impersonation_url` for the service account, and `credential_source.url` the
identity endpoint with `resource` and `client_id`, `headers` `X-IDENTITY-HEADER`, format
`json` with `subject_token_field_name = access_token`. `GOOGLE_APPLICATION_CREDENTIALS`
pointed at it; the unit had the `gcs` backend (`spike/a2g`) and a `google_storage_bucket_object`
data source.

| Command | Result |
|---|---|
| `tofu init` | exit 0 |
| `tofu plan -lock=false` | exit 2: state read, the data source refreshed through the provider, only a new output to add |
| `tofu plan` (with the lock) | did not finish: OpenTofu waits on the refused lock (the known behaviour of the `gcs` backend, docs/validation-gcp.md); killed after 45 s |

## Decisions

- **The audience is an application of the deployment**, not `api://AzureADTokenExchange`.
  That one needs no application, but Entra issues it to every identity in the tenant, so
  only the service account binding would separate runners from anything else. With an
  application that requires assignment, Entra refuses the token to any identity not assigned
  the `runner` role, which is the restriction FR-057 asks for.
- **The ID URI is `api://<tenant>/<name>-gcp-<suffix>`**, a form Entra accepts on a
  single-tenant application without a verified domain. It is derived from the deployment's
  name and random suffix, so `deploy/azure` can give the runners their settings before the
  cross-cloud root exists, and a redeployment never meets a URI still held by a deleted
  application.
- **The issuer is the v1 issuer with its trailing slash**, exactly as in the tokens, though
  Google also accepted it without. Tokens stay v1 (`requested_access_token_version` unset), so
  `aud` is the ID URI the provider allows.
- **The provider's condition requires the runner role and a known subject**:
  `'runner' in assertion.roles && assertion.sub in [<runner principal IDs>]`, on top of the
  issuer and audience. Each service account still trusts exactly one subject.
- **The credential file points at the runner, not at the identity endpoint.** The spike's
  file worked, but it holds the container's `X-IDENTITY-HEADER`. The runner instead serves
  the managed identity's token for the audience, and only that, on a loopback address while
  the run lasts, and the file's `credential_source.url` points there (`PrepareGCP` in
  `internal/cloud/azure/identity.go`). The file then holds no secret, and Google's library
  fetches a fresh token whenever it needs one.
- **Names are derived, not passed back**: the pool ID `<name>-az-<suffix>` (Google keeps a
  deleted pool's ID for 30 days, so a fixed ID would block a redeployment), the provider
  `entra`, and each workspace's service account `<name>-xc-<workspace>`. `deploy/azure`
  writes them into the runner's settings and its `crosscloud_inputs` output;
  `deploy/crosscloud/azure-host-gcp-state` creates them.
- **Rights**: the deployer of `deploy/azure` (`Application.ReadWrite.OwnedBy`) created the
  audience application, required assignment, and assigned the role (as the [app-role spike](azure-identity-ingress.md) found for the
  API application). The GCP side needs Owner on the project only.

## Limits found

- **Managed identity tokens last 24 hours.** A token for the audience that leaked from a run
  could be exchanged at Google for that workspace's service account (read access to its
  state) until it expires. The loopback endpoint hands out only that token, which code in
  the runner could already get from the identity endpoint, and the tools never print it;
  output is still secret-scanned. Tokens the endpoint serves are not added to the exact-value
  scrub set, as with the existing Azure token endpoint for the `azurerm` provider.
- **A deleted pool's ID is kept for 30 days** (Google), and a deleted application keeps its
  ID URI while it is in Entra's deleted items; both names include the deployment's random
  suffix for that reason.

## Live run on the platform

2026-11-21, the same subscription and project, OpenTofu 1.13.9, images built with
`make images` from the branch and pushed by digest to a Basic registry in the subscription.
State: one bucket and one storage account holding [the mixed sample
estate](../../examples/sample-estate/mixed)'s two units under `azure-host/`, each applied once
by the deployer and its state uploaded where the unit's backend keeps it.

**The Azure host could not be deployed in full.** The subscription allows one Container Apps
environment, and another deployment in the same subscription created one minutes after this
spike's environment was deleted. `deploy/azure` with `gcp_state` and a `mixed` workspace (a
gcs and an azurerm location) planned 59 resources and applied everything up to the
environment, which Azure refused (`MaxNumberOfRegionalEnvironmentsInSubExceeded`); that
partial deployment was destroyed. So the path through the Plan API, the dispatch queue, and a
Container Apps job was **not** run with GCP state. What was run instead:

| Step | Result |
|---|---|
| `deploy/crosscloud/azure-host-gcp-state`, applied for real with the inputs `deploy/azure` derives (a name, the tenant, the project, `api://<tenant>/<name>-gcp-<suffix>`, a pool ID, provider `entra`) and one workspace whose managed identity was created for the purpose | 18 resources: the audience application (ID URI accepted, assignment required, the `runner` role assigned to that identity only), the pool and the provider with the condition `'runner' in assertion.roles && assertion.sub in [...]`, the workspace's service account with that one subject as impersonator, a managed folder for the workspace's prefix with object viewer, and the plan-reader role in the project |
| `TestGCPFederationLive` (`internal/cloud/azure/identity_live_test.go`), the runner's own code, run in an Azure Container Registry task step with that managed identity (the identity reached through IMDS rather than Container Apps' identity endpoint; `azidentity` handles both) and the runner image's tools | **pass**, 7.6 s: `StateExists` found the unit's state through the federation; the same lookup under the other host's prefix was refused (403, no `storage.objects.get` there); `PrepareGCP` set `GOOGLE_APPLICATION_CREDENTIALS` and nothing else; `tofu init` exit 0 and `tofu plan -lock=false` exit 0, "No changes", with `data.google_storage_bucket.state` read through the federated identity |

Together with the spike, this covers each link the runner uses on the Azure host (the
audience restriction, the issuer, the provider's condition, the single-subject binding, the
URL-sourced file pointing at the runner's loopback endpoint, the gcs backend and provider,
and the read-only grants). It does not cover the Container Apps identity endpoint behind the
runner's credential in a deployed job, which the platform's Azure runs use for every plan.
Everything was destroyed afterwards.

## Through the whole platform

2026-11-22, the same subscription and project, OpenTofu 1.13.9, the images and CLI built from
the branch, on a fresh minimal-profile deployment of `deploy/azure` with the sample estate
(the one measured in [validation.md](../validation.md#azure-host)). Every step followed
[deploy/crosscloud/README.md](../../deploy/crosscloud/README.md) and
[examples/sample-estate/mixed](../../examples/sample-estate/mixed/README.md).

| Step | Result |
|---|---|
| A bucket with uniform bucket-level access in the project; the mixed estate's two units filled in and applied by the deployer, the Azure unit's state under `mixed/` in the sample estate's state container | both applied; each unit's random `marker_id` only in its state |
| `deploy/azure` with `gcp_state` and a workspace `mixed` (an `azurerm` location, prefix `mixed/`, Reader on the state account's resource group; a `gcs` location, prefix `mixed/`) | 13 resources added in 1 min 50 s, no change to anything else; `crosscloud_inputs` named the audience `api://<tenant>/<name>-gcp-<suffix>`, the pool `<name>-az-<suffix>`, provider `entra`, and the service account `<name>-xc-mixed` |
| `deploy/crosscloud/azure-host-gcp-state` with that output and `read_scopes = { mixed = [<project>] }` | 18 resources in 2 min 28 s |
| `iac plan --all live --workspace mixed`, as an assigned developer with a client-credential token | **exit 0 in 48 s**, one run: `=== plan: live/azure-state ===` and `=== plan: live/gcp-state ===`, both "No changes" after a refresh (the resource group through Resource Manager, the bucket through the federated service account) |
| `TestCrossCloudLive` (`tests/e2e/crosscloud_test.go`) | **pass** (73 s): the same plan, exit 0 in 69 s; no user-managed key on the plan service account, no HMAC key in the project, no password or certificate on the deployment's three applications or the audience application |
| The mixed unit's Azure state planned with `--workspace payments-dev` | denied by `location_rule` (exit 3) |

The runner's log for the run shows every gate passed: `credentials` in 1 ms (the federated
file points at the runner's own loopback endpoint, so nothing is fetched until a tool asks),
`state` in 1.2 s (both units' state found, one in each cloud), and `plan` in 12.7 s for the two
units. Nothing was written to either state: plans run with `-lock=false`, and the service
account holds only object viewer on the managed folder.

**Found and fixed:** `TestCrossCloudLive` ran `iac login --from` on the Azure host, which
starts an interactive browser sign-in on the machine running the test, although the test's
credential is `IAC_TOKEN`. On the Azure host it now writes the settings `iac login` would save
(API URL, host, catalog) and signs nothing in, as the conformance suite does.

**Teardown.** The cross-cloud root (18 destroyed in 51 s), then `gcp_state` and the workspace
taken out of `deploy/azure` (13 destroyed), then the bucket. Google keeps the deleted pool's
ID for 30 days and Entra keeps the deleted audience application for 30 days; both were left to
expire. Their names include the deployment's random suffix, so a new deployment does not
collide with them.

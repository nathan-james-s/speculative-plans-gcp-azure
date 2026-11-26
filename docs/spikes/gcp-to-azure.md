# Spike: Google service account to Azure from a Cloud Run job

This page is a dated record of an experiment run while the platform was being designed, kept
as the evidence behind a design decision. It is for readers who want to check that evidence;
you do not need it to deploy or operate the platform. It describes the code, names, and
defaults of its date, which may have changed since: current behaviour is in
[decisions.md](../decisions.md) and the deployment guides.

Date: 2026-11-21. Accounts: an organization-less GCP project (region `us-central1`) and a test
Azure subscription (region `eastus`), both used only for this project. Tools: OpenTofu 1.13.9,
`hashicorp/google` 7.x, `hashicorp/azurerm` 5.14.0, and in the job the runner image's tools
(OpenTofu 1.13.9 with the `azurerm` provider from its mirror) plus `curl` and `jq`.

Research item tested: [GCP host reading Azure](../../specs/001-speculative-plan-platform/research.md#r26-gcp-host-reading-azure) (a Google service account reaches Azure through a federated
credential on a user-assigned managed identity, with a token file and no stored secret).

## What was run

One OpenTofu root created, and later destroyed:

- **GCP**: a service account for the job (no role, no key) and a Cloud Run job running as it,
  with no VPC connector, so with Cloud Run's default internet egress (see
  [egress](#egress-on-the-gcp-minimal-profile) for why).
- **Azure**: a storage account with a `tfstate` container; a user-assigned managed identity
  with one federated credential (issuer `https://accounts.google.com`, subject the service
  account's unique ID, audience `api://AzureADTokenExchange`); Storage Blob Data Reader on the
  container with the prefix condition `modules/azure-workspace` uses (`spike/`); Reader on the
  resource group; and a second managed identity with no federated credential.
- Two copies of a real state file (from an apply of a `terraform_data` resource) at
  `spike/g2a/terraform.tfstate` and `other/terraform.tfstate`. They were uploaded by the
  deployer with the account key, which was then turned off on the account, so every read
  below used Entra.

The job's script asked the metadata server for ID tokens, exchanged them at Entra's token
endpoint, used the results against Blob Storage, and ran OpenTofu with the `azurerm` backend
and provider. It printed only claim names, booleans, and status codes.

## Results (measured)

### The Google ID token

`GET /computeMetadata/v1/instance/service-accounts/default/identity?audience=api://AzureADTokenExchange`
(with and without `format=full`):

| Claim | Value |
|---|---|
| `iss` | `https://accounts.google.com` |
| `aud` | `api://AzureADTokenExchange`, as requested |
| `sub` | the service account's unique ID (numeric), the same as `azp` |
| lifetime | 3600 s |

### The exchange at Entra

`POST https://login.microsoftonline.com/<tenant>/oauth2/v2.0/token` with
`grant_type=client_credentials`, `client_assertion_type=...jwt-bearer`, the ID token as
`client_assertion`, and the managed identity's client ID:

| Request | Result |
|---|---|
| The workspace identity, scope `https://storage.azure.com/.default` | **200** |
| The same, scope `https://management.azure.com/.default` | **200** |
| The same with the `format=full` token | **200** |
| An identity with no federated credential | **401** `AADSTS70025` (no federated identity credentials) |
| A token with another audience (`api://not-the-exchange`) | **401** `AADSTS700212` (no matching federated identity record for the audience) |

### Blob Storage with the exchanged token

| Request | Result |
|---|---|
| Read `spike/g2a/terraform.tfstate` | **200** |
| Read `other/terraform.tfstate` | **403** (outside the prefix) |
| List with prefix `spike/` | **200** |
| List with prefix `other/` | **403** |
| Write a blob under `spike/` | **403** |
| Acquire a lease (a state lock) on the state blob | **403** |

### OpenTofu with a token file

`ARM_USE_OIDC=true`, `ARM_OIDC_TOKEN_FILE_PATH=<file holding the ID token>`, the identity's
`ARM_CLIENT_ID`, `ARM_TENANT_ID`, `ARM_SUBSCRIPTION_ID`, `ARM_USE_AZUREAD=true`,
`ARM_STORAGE_USE_AZUREAD=true`, `ARM_RESOURCE_PROVIDER_REGISTRATIONS=none`, a unit with the
`azurerm` backend (`use_azuread_auth = true`, key `spike/g2a/terraform.tfstate`) and a
`data "azurerm_resource_group"`:

| Command | Result |
|---|---|
| `tofu init` | exit 0: the backend authenticated with the token file |
| `tofu plan -lock=false` | exit 2: state read (the `terraform_data` resource unchanged), the data source refreshed through the provider (`rg_found = true`), only a new output to add |
| `tofu plan` (with the lock) | exit 1: `Error acquiring the state lock`, `403 AuthorizationPermissionMismatch` on the lease |
| `tofu plan -lock=false` with the token in `ARM_OIDC_TOKEN` instead | exit 2, the same |

## Decisions

- **The federated credential is the trust**: issuer `https://accounts.google.com`, subject the
  workspace service account's **unique ID** (the token's `sub`; not its email), audience
  `api://AzureADTokenExchange`. Any other Google identity, or another audience, is refused by
  Entra. Google issues ID tokens for any audience to any identity (accepted exception 3), so
  the audience restricts nothing here; the subject does.
- **The runner writes the ID token to a file** in its credential directory and sets
  `ARM_USE_OIDC` and `ARM_OIDC_TOKEN_FILE_PATH`, the identity's client ID, the tenant, and the
  subscription (`PrepareAzure` in `internal/cloud/gcp/identity.go`). The file is scrubbed from
  output like every credential file. Nothing is stored: the token comes from the metadata
  server at run start and lasts one hour.
- **One managed identity per workspace** in the state's subscription, created by
  `deploy/crosscloud/gcp-host-azure-state` with Storage Blob Data Reader (prefix condition)
  and Reader, as on the Azure host. The root needs no GCP access; it reads the subjects from
  `deploy/gcp`'s `crosscloud_inputs`.
- **The client ID goes back to `deploy/gcp`.** A managed identity's client ID is assigned by
  Azure, and the service account's unique ID by Google, so neither side can be created first
  with the other's ID known. The order is: `deploy/gcp` with `azure_state`, the cross-cloud
  root, then `deploy/gcp` again with the root's `azure_state` output (which adds
  `client_ids`). Until then the runner has no Azure identity, and a plan of the workspace's
  azurerm units fails with "Credentials for azure could not be prepared".

## Limits found

- **One hour per run.** The OpenTofu provider and backend read the token file when they start,
  and the Google ID token expires after an hour, so a unit that starts more than about an hour
  after the run began would be refused by Entra. Runs default to 30 minutes; a run with
  `run_timeout_minutes` above 60 and many Azure units could hit it.

## Egress on the GCP minimal profile

The spike's job had internet egress on purpose. A runner on the GCP minimal profile reaches
Google APIs and nothing else (`modules/gcp-platform/network.tf`; the accepted exception in
docs/decisions.md), so it can reach neither `login.microsoftonline.com` nor
`<account>.blob.core.windows.net`. **Planning Azure state from the GCP host needs an egress
path the minimal profile does not have.** The live run below proves both halves: with a
test-only path the plan works, and without it the run fails before any tool starts.

Closing this is a decision above this feature: the constitution and docs/decisions.md say
that on the GCP minimal profile runners reach Google APIs "and no other host". Two options,
both with Cloud NAT (no fixed charge beyond the NAT addresses, about 0.005 USD an hour each,
and per-GB processing):

- an opt-in per workspace: VPC firewall rules allowing TCP 443 to Azure's published
  service-tag ranges (`AzureActiveDirectory`, `AzureResourceManager`, and `Storage.<region>`
  of the state accounts; 672 IPv4 ranges for East US on the day of the run), on a network tag
  only the runners of workspaces with azurerm state carry. Like Google's ranges, these are
  shared by every Azure customer, so code that got past the source check could reach any
  Azure storage account in the region: a second documented exception;
- the hardened profile's FQDN rules (Cloud NGFW, in research.md's GCP egress decision), once built.

## Live run on the platform

2026-11-21, the same project and subscription, OpenTofu 1.13.9, images built with
`make images` from the branch and pushed by digest to an Artifact Registry repository in the
project. State: one storage account (account keys turned off after the deployer uploaded the
state with the key) and one bucket, holding [the mixed sample
estate](../../examples/sample-estate/mixed)'s two units under `gcp-host/`, each applied once
by the deployer with a local backend and its state uploaded where the unit's backend keeps it.

| Step | Result | Time |
|---|---|---|
| `deploy/gcp`, one workspace `mixed` with a gcs and an azurerm location, `read_scopes` the project, `azure_state = { tenant_id, subscription_id }` | 55 resources; the `azure_state_bound` check warned that `mixed` has no Azure identity yet, as intended | 6 min 18 s |
| `deploy/crosscloud/gcp-host-azure-state` with that root's `crosscloud_inputs`, Reader on the state's resource group | 7 resources: resource group, managed identity, federated credential, Storage Blob Data Reader (prefix condition), Reader, and the checks | about 1.5 min (60 s of it the RBAC wait) |
| `deploy/gcp` again with the root's `azure_state` output (`client_ids`) | 3 changed: the workspace's job got `SPECPLAN_AZURE_FEDERATION` | about 1 min |
| Test-only egress: Cloud NAT and three firewall rules allowing TCP 443 to the ranges above for the runner tag | 5 resources | about 1 min |
| `iac plan --all live --workspace mixed` as a developer (gcloud sign-in) | **exit 0, one run, one result**: `live/azure-state` and `live/gcp-state` both "No changes", each having refreshed its data source (a resource group through the Azure federation; the bucket with the workspace's own service account) | 2 min 23 s |
| `tests/e2e/crosscloud_test.go` `TestCrossCloudLive` (`SPECPLAN_E2E_XC_HOST=gcp`) | **pass**: the plan again (exit 0, both units), and the workspace's managed identity has exactly one federated credential, issuer Google, a numeric subject, audience `api://AzureADTokenExchange` | 1 min 59 s |
| The egress removed, the same plan | **exit 1**: "Whether unit `live/azure-state` has state could not be checked"; the runner logged an `i/o timeout` dialing `login.microsoftonline.com` | |

Each run's state was read without a lock and unchanged. Everything was destroyed afterwards
(the runner network stays held by Cloud Run for up to two hours after jobs ran, as in earlier
runs).

## Through the hardened profile, with no test-only path

2026-11-22, the same project and subscription: the egress question above closed the way
[gcp-hardened.md](gcp-hardened.md#the-cross-cloud-egress-question) recommended. `deploy/gcp`
with `profile = "hardened"` and `azure_state`, no Cloud NAT and no firewall rule for Azure
ranges; the runners' allowlist on the proxy was only what the root adds for `azure_state`
(`login.microsoftonline.com`, `management.azure.com`, and the state account's blob endpoint).
Full record: [validation-gcp.md](../validation-gcp.md#azure-state-through-the-hardened-profile-2026-11-22).

| Step | Result |
|---|---|
| `deploy/gcp` (hardened, `azure_state`), the cross-cloud root, `deploy/gcp` again with `client_ids` | 115 resources in 7 min 10 s; 7 in 2 min 37 s; 3 changed in 13 s |
| `iac plan --all live --workspace mixed` | **exit 0, one run, one result**: both units "No changes", each having refreshed its data source; the Entra token exchange, Blob Storage, and Resource Manager all went through the proxy (its log shows the three names, nothing else) |
| `TestCrossCloudLive` | **pass**: the plan again, and the managed identity trusts exactly one Google subject |
| A second storage account's endpoint from the runner network | **refused by the proxy** (`status=502`), by name and at the allowed account's address |

So a GCP host plans Azure state end to end with no stored credential and no egress beyond
three names, on the hardened profile. The minimal profile still reaches Google APIs only and
cannot plan Azure state; that stays the documented choice.

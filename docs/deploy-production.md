# Running a deployment for real

[deploy-azure.md](deploy-azure.md) and [deploy-gcp.md](deploy-gcp.md) get a platform running
from a laptop with Owner rights and local state. For a deployment people depend on, change
five things: where it lives, where its state lives, who deploys it, with which rights, and
how workload owners give it read access. Two more items cover logging access to your own
state storage and checking the platform's permissions every day.

This page is for whoever will own such a deployment. Read the deploy guide for your host
first, and [operations.md](operations.md) for day-to-day changes. "The roots" are the two
Terraform/OpenTofu configurations, `deploy/azure` and `deploy/gcp`; a **plan identity** is a
workspace's read-only cloud identity; a **workload owner** is whoever owns the subscriptions
or projects whose infrastructure is planned. What each default trades away is in
[decisions.md](decisions.md), and the threat model in [security-model.md](security-model.md).

**Status of this page.** The settings below that come from the roots (backend blocks,
outputs, roles the roots create) are taken from the code. The CI and narrower-role recipes
have **not** been run against this platform; they are starting points built from the roots'
own preflight checks and resource lists. Test them in a scratch subscription or project
first.

## A dedicated subscription or project

Run the platform in its own Azure subscription or GCP project, with nothing else in it.

- The plan identities' read access is easy to review when nothing else shares the scope. A
  workspace's `read_scopes` should name the workloads' subscriptions or projects, not the
  platform's own.
- On Azure, the subscription may hold only one Container Apps environment (measured on the
  subscriptions used to build this), and the platform needs it.
- On GCP, the root changes project-wide settings: it removes the Editor role from the default
  compute service account, turns on Data Access audit logs for Cloud Storage, Secret
  Manager, and Firestore, and (with `exclude_api_request_logs`, on by default) adds an
  exclusion on the `_Default` log sink for the Plan API's own request logs. Those are good
  defaults, but they apply to everything in the project.
- Costs, budgets, and access logs are then the platform's alone.
- Keep the images in your own account, so the platform does not depend on a public registry
  staying up: push them to a registry you own (`image_registry` on Azure, any Artifact
  Registry repository in the project on GCP), or set `image_mirror` to have the root create a
  registry that caches the public images by digest. The mirror is validated offline only.

### State in other subscriptions or projects

With the platform in a subscription or project of its own, the state it plans is usually
somewhere else:

- **Azure host: state accounts can be in other subscriptions of the same tenant.** Give the
  state location the subscription that holds its storage account:

  ```hcl
  state_locations = [
    { backend = "azurerm", account = "stpaymentsstate", container = "tfstate",
      prefix = "payments/", subscription_id = "<state subscription id>" },
  ]
  ```

  The platform root then grants nothing for that location (its deployer has no rights in
  that subscription and needs none), and the state subscription's owner applies
  [`deploy/crosssub/azure-state`](../deploy/crosssub/azure-state/README.md) there, with two
  outputs of the platform root: `workspace_identities` (the plan identities' principal IDs)
  and `crosssub_inputs.<state subscription id>` (the tenant, the platform's subscription,
  and each workspace's locations in that subscription). That root grants each workspace's
  plan identity Storage Blob Data Reader on its own containers, with the same ABAC
  condition for a prefix that the platform root uses in its own subscription
  (`modules/azure-state-read`): reads and lists under the prefix, no write, no delete, no
  lease. It creates nothing else, and nothing above subscription level; it needs Owner or
  User Access Administrator in the state subscription only. Apply it after the platform
  root (the identities must exist), and again whenever a workspace's locations there
  change. Until it is applied, runs that read that state fail with an authorization error;
  the runner and the Plan API treat the location exactly as one in the platform's
  subscription (a storage account name is unique across Azure). The subscriptions must be
  in one tenant: a managed identity can't hold a role in another tenant's subscription.

  **This has not run on a real deployment.** The tenant this platform is tested in has a
  single subscription, so only the offline tests exist (`deploy/crosssub/azure-state/tests`,
  and the platform root's tests of `crosssub_inputs`); that Azure enforces the condition the
  same way across subscriptions, and that the azurerm backend reads such state with the
  runner's identity, are untested.
- **GCP host: state buckets can be in other projects**, but the root creates a managed folder
  and an IAM grant in each state bucket, so the deployer needs the right to do that on the
  bucket (`storage.managedFolders.create` and to set its IAM policy, or
  `roles/storage.admin` on the bucket). A workload owner cannot do this step on the
  deployer's behalf today.
- **Read scopes** (the subscriptions, resource groups, or projects a plan identity refreshes)
  do not have this limit: leave `read_scopes` empty and let the workload owner grant access,
  as below.

## How workload owners grant read access

A plan identity needs two kinds of read access: its state, and the resources the plan
refreshes. The deployer does not need any rights on the workloads' scopes if their owners
grant the second kind themselves. Get the identities from the deployment's
`workspace_identities` output and send each workload owner theirs.

**Azure.** The plan identity is a managed identity; grant its `principal_id`.

```bash
az role assignment create \
  --assignee-object-id <principal_id> --assignee-principal-type ServicePrincipal \
  --role Reader \
  --scope /subscriptions/<workload subscription>/resourceGroups/<resource group>
```

Reader is the default the root itself grants. Grant nothing that can write, and no
key-listing action (`listKeys`, `listkeys/action`, and the like): those return keys or
settings that can hold them, and a storage key can write state. The root no longer lets
`extra_read_actions` add one either; it accepts only `/read` actions on Azure
([modules/read-actions](../modules/read-actions/README.md)), and the permission drift check
applies the same rule to what you grant yourself. A resource type whose refresh needs a key
can't be refreshed by a plan identity.

**GCP.** The plan identity is a service account; grant its `member`. Never grant
`roles/viewer`: it reads every Firestore document in the project, and a project viewer can
read every object in any bucket that keeps the default bucket policy, including state
([spikes/gcp-readonly-plan.md](spikes/gcp-readonly-plan.md)). Create a custom role with
control-plane `get` and `list` permissions for the resource types the plans touch, and grant
that:

```bash
gcloud iam roles create specplan_plan_reader --project <workload project> \
  --title "Speculative plan reader" \
  --permissions resourcemanager.projects.get,storage.buckets.get,iam.serviceAccounts.get,secretmanager.secrets.get,secretmanager.versions.get
gcloud projects add-iam-policy-binding <workload project> \
  --member serviceAccount:<service account email> \
  --role projects/<workload project>/roles/specplan_plan_reader
```

The list above is the set measured to refresh a bucket, a service account, and a secret.
`base_read_permissions` in [`deploy/gcp/main.tf`](../deploy/gcp/main.tf) is the fuller list
the root uses when it manages the role itself. Leave out object reads (`storage.objects.*`),
Firestore, secret payloads (`secretmanager.versions.access`), and anything that writes.

For state you own on GCP: if anything in the bucket's project holds `roles/viewer`, remove the
`projectViewer` members from the bucket's `roles/storage.legacyBucketReader` and
`roles/storage.legacyObjectReader`.

## A remote backend for the deployment's own state

Local state is for trying the platform out. The deployment's state holds no secret values
(secrets are created empty or with a placeholder, and no platform identity has a key), with
one exception you opt into: on GCP, an `oauth_client_secret` you set, which Google treats as
non-confidential for Desktop clients. The state also describes every identity and grant, so
keep it private and somewhere no platform identity can read.

Both roots have a commented example in `versions.tf`. Add a `backend.tf` in your copy of the
root:

```hcl
# deploy/azure/backend.tf
terraform {
  backend "azurerm" {
    resource_group_name  = "<resource group>"
    storage_account_name = "<account>"
    container_name       = "tfstate"
    key                  = "specplan.tfstate"
    use_azuread_auth     = true
  }
}
```

```hcl
# deploy/gcp/backend.tf
terraform {
  backend "gcs" {
    bucket = "<bucket>"
    prefix = "specplan/gcp"
  }
}
```

Then run `init` again (it offers to copy local state across). Keep that storage account or
bucket outside the platform's subscription or project, give only the deployer access to it,
and leave state locking on for the deployer. (Locking is off only for the platform's plan
identities, which never write state.)

## Deploy from CI without stored keys

Deploy from a pipeline that signs in by OpenID Connect (OIDC) federation, so no secret is
stored anywhere. The examples use GitHub Actions; other CI systems with an OIDC issuer work
the same way.

Deploy with the **same identity every time**. On Azure the root makes the deployer the owner
of the three Entra applications, and a deployer that holds `Application.ReadWrite.OwnedBy`
can change only applications it owns. Switching from a person to a pipeline means moving
ownership of those applications first.

### Azure

1. Create an application (or a user-assigned managed identity) for the pipeline, give it the
   rights in [Required rights](deploy-azure.md#required-rights) or the narrower set below,
   and add a federated credential that trusts your repository:

   ```bash
   az ad app federated-credential create --id <pipeline application id> --parameters '{
     "name": "specplan-deploy",
     "issuer": "https://token.actions.githubusercontent.com",
     "subject": "repo:<owner>/<repository>:environment:<environment>",
     "audiences": ["api://AzureADTokenExchange"]
   }'
   ```

2. In the workflow, request an ID token and let the providers use it:

   ```yaml
   permissions:
     id-token: write
     contents: read
   env:
     ARM_USE_OIDC: "true"
     ARM_CLIENT_ID: <pipeline application id>
     ARM_TENANT_ID: <tenant id>
     ARM_SUBSCRIPTION_ID: <subscription id>
   ```

   Pin every action to a commit hash, as this repository's own workflows do. The root uses
   the `azurerm`, `azuread`, `azapi`, and `msgraph` providers; check that each one you run
   picks up OIDC from these variables (not tested here).

3. Bind the federated credential's subject to a protected environment so only approved runs
   can deploy.

### GCP

1. Create a workload identity pool and a GitHub provider that accepts only your repository,
   and let it act as a deployer service account:

   ```bash
   gcloud iam workload-identity-pools create specplan-ci --location=global --project <project>
   gcloud iam workload-identity-pools providers create-oidc github --location=global \
     --workload-identity-pool=specplan-ci --project <project> \
     --issuer-uri=https://token.actions.githubusercontent.com \
     --attribute-mapping=google.subject=assertion.sub,attribute.repository=assertion.repository \
     --attribute-condition="assertion.repository == '<owner>/<repository>'"
   gcloud iam service-accounts add-iam-policy-binding <deployer service account email> \
     --role=roles/iam.workloadIdentityUser \
     --member="principalSet://iam.googleapis.com/projects/<project number>/locations/global/workloadIdentityPools/specplan-ci/attribute.repository/<owner>/<repository>"
   ```

   Pools and providers are project-level resources, so this needs no organization rights.

2. In the workflow, authenticate with the `google-github-actions/auth` action (pinned to a
   commit hash) using that provider and service account, with `id-token: write` permission.

3. The root's preflight reads the deployer's email to check for `roles/owner`. If it cannot
   read the email, it skips that check with a warning.

## A narrower deployer role than Owner

Owner is what the roots were tested with. Both roots need to create role assignments, which
is the power that makes Owner dangerous, so a narrower role is narrower only in what else it
can touch. These are **untested** starting points.

### Azure

The preflight ([`deploy/azure/preflight/main.tf`](../deploy/azure/preflight/main.tf)) lists
the actions the deploy performs: resource groups, role assignments and role definitions
(write and delete), Container Apps environments, apps and jobs, storage accounts and their
management policies, Key Vaults and secrets, managed identities, Log Analytics workspaces,
diagnostic settings, resource provider registration, budgets when `budget` is set, and
container registries and their cache rules when `image_mirror` is on, a data collection rule
(the audit workspace's transformation), and a Consumption Logic App (the sweep trigger). On
the hardened profile the list adds a virtual network and its subnets, a route table, network
security groups, the proxy VM and its network interface, tags, and delete locks
(`Microsoft.Authorization/locks/write`).

A candidate split:

- **Contributor** on the subscription, for every resource;
- a **custom role** with `Microsoft.Authorization/roleAssignments/write`,
  `roleAssignments/delete`, `roleDefinitions/write`, and `roleDefinitions/delete` (and, on
  the hardened profile, `locks/write` and `locks/delete`), which Contributor excludes.
  Azure lets you put a condition on this role's assignment that limits which roles it may
  assign. The roots assign only: Storage Blob Data Contributor, Storage
  Blob Data Reader, Storage Table Data Contributor, Storage Queue Data Message Sender,
  Storage Queue Data Message Processor, Storage Queue Data Reader, Reader, Key Vault Secrets
  User, AcrPull (with `image_registry` or `image_mirror`), and the custom roles the root
  defines (the runner blob role; with a plan policy archive, a writer and a reader role for
  that one object; a scoped reader role for a read scope that contains the platform's
  resource group; and, with `extra_read_actions`, a plan-reader role);
- the Graph application permission `Application.ReadWrite.OwnedBy`, as before, plus
  `Application.Read.All` when a service caller is an Entra agent identity.

The preflight checks effective actions, so it will tell you at plan time if this split misses
one.

### GCP

The preflight insists on a direct `roles/owner` binding. With a narrower set, set
`preflight_owner_via_group = true`, which skips that check, and rely on the apply's own
errors. The root creates these resource types: project services, Firestore databases and
documents, buckets and their IAM, managed folders and their IAM, service accounts, custom
roles, project IAM members (with conditions) and audit configuration, Cloud Run services and
jobs and job IAM, a VPC, subnet, firewall rules, a private DNS zone and records, Secret
Manager secrets and their IAM, a log bucket, a log sink and (by default) an exclusion, a Cloud
Scheduler job, and, with `image_mirror`, Artifact Registry repositories; with a warm runner,
a Cloud Run worker pool and a Pub/Sub topic and subscription with their IAM; on the hardened
profile, the proxy VM and routes. A candidate set of predefined roles covering them: Service
Usage Admin, Project IAM Admin, Role Administrator, Service Account Admin, Service Account
User, Cloud Run Admin, Storage Admin, Cloud Datastore Owner, Compute Network Admin, Compute
Security Admin, DNS Administrator, Secret Manager Admin, Logs Configuration Writer, Cloud
Scheduler Admin, and, for the mirror, Artifact Registry Administrator; for a warm runner,
Pub/Sub Admin; for the hardened profile, Compute Instance Admin. Project IAM Admin can
grant any role in the project, so it is close to Owner in effect.

## Log access to your own state storage

The platform logs access to its own storage and secrets. It cannot do the same for state
storage it does not own, and that log is the evidence that callers never read state and that
plan identities only read. Turn it on for every state account or bucket the platform reads.

**Azure.** Send the storage account's blob logs to a Log Analytics workspace with a
diagnostic setting, as the platform does for its own account
(`modules/azure-platform/monitoring.tf`):

```hcl
resource "azurerm_monitor_diagnostic_setting" "state_access" {
  name                       = "state-access"
  target_resource_id         = "${azurerm_storage_account.state.id}/blobServices/default"
  log_analytics_workspace_id = azurerm_log_analytics_workspace.audit.id

  enabled_log {
    category = "StorageRead"
  }
  enabled_log {
    category = "StorageWrite"
  }
  enabled_log {
    category = "StorageDelete"
  }
}
```

Each plan reads the state blob and lists the container; writes and lease attempts by a plan
identity should never appear. Log rows cost ingestion beyond the free allowance; see
[cost.md](cost.md).

**GCP.** Turn on Data Access audit logs for Cloud Storage in the project that holds the state
bucket, as the platform does for its own project (`modules/gcp-platform/main.tf`):

```hcl
resource "google_project_iam_audit_config" "state_access" {
  project = "<state project>"
  service = "storage.googleapis.com"
  audit_log_config {
    log_type = "DATA_READ"
  }
  audit_log_config {
    log_type = "DATA_WRITE"
  }
}
```

The end-to-end check used exactly this log to list everything a plan identity did to the
state bucket over eight runs: reads of its own units' state objects and lists, and no
create, update, or delete
([spikes/gcp-e2e-plan.md](spikes/gcp-e2e-plan.md) section 2). In Cloud Logging, filter on
`logName:"cloudaudit.googleapis.com%2Fdata_access"` and
`protoPayload.serviceName="storage.googleapis.com"`.

## Check permissions every day

[`.github/workflows/permcheck.yml`](../.github/workflows/permcheck.yml) reads a live
deployment's role assignments, role definitions, and credentials every day and on demand, and
fails if any plan identity can write, lock, or read across workspaces, any runner identity can
reach the shared records, any caller can reach state or secrets, or any platform identity has
a key, client secret, unexpected federated credential, or (on GCP) HMAC key. The rules are in
`tests/conformance/permcheck`. It signs in by OIDC federation with read-only rights and stores
no secret; the comment at the top of the workflow lists the repository variables to set. Each
job is skipped until they are set. The same checks ran against real deployments inside the
conformance suite; the workflow itself has not been connected to a deployment yet.

## Planned

- A way for workload owners to register state locations without a change to the platform
  root (Azure: the state subscription's owner grants access with
  `deploy/crosssub/azure-state`, but the location is still listed in the platform root).
- Production guidance for the cross-cloud roots (their own remote backend, and the deployer
  they need in the other cloud). The roots are built, with short-lived federated tokens only;
  see [deploy/crosscloud](../deploy/crosscloud/README.md) and, for a GCP host,
  [State in Azure](deploy-gcp.md#state-in-azure).

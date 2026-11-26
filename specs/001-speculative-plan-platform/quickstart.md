# Quickstart and Validation Guide

How to prove the feature works end to end on each host, with the commands that exist today.
The deploy guides ([docs/deploy-azure.md](../../docs/deploy-azure.md),
[docs/deploy-gcp.md](../../docs/deploy-gcp.md)) have the full detail; the recorded real-cloud
runs are in [docs/validation-azure.md](../../docs/validation-azure.md) and
[docs/validation-gcp.md](../../docs/validation-gcp.md).

## Prerequisites

- Terraform 1.13 or later, or OpenTofu 1.13 or later; Go 1.27 (to build the CLI and run the
  suites); Docker (to build the images until a release is published); Terragrunt, conftest,
  and gitleaks for the local harness.
- Azure host: Owner of a subscription with no Container Apps environment yet, and the right to
  register applications. Sign in with `az login` or the `ARM_*` variables.
- GCP host: Owner of a project with billing linked. Sign in with
  `gcloud auth application-default login` or `GOOGLE_APPLICATION_CREDENTIALS`.
- Cross-cloud scenarios: both of the above (see section 4).

## 0. Without a cloud

```bash
make dev-sample          # terminal 1: the Plan API with in-memory stores and the local estate
make e2e-local           # or: the local end-to-end suite, which runs the same scenarios
```

The README's "Try it locally" section walks through the same scenarios by hand.

## 1. Deploy (US1)

The deploy is one apply, but a first deployment has steps around it: build and push the images
(until a release exists), and, for the sample estate, set the planted secret and apply its
units. Nothing is done in a cloud console, except the optional OAuth client on GCP.

```bash
make images REGISTRY=<registry>/<path> TAG=<tag>    # then push both and note the digests
cd deploy/azure                                      # or deploy/gcp
cp example.tfvars terraform.tfvars
# set the subscription or project, region, images (by digest), admins, and
# deploy_sample_estate = true (it is off by default)
tofu init && tofu apply                              # or: terraform init && terraform apply
```

Expected: apply completes on the first attempt (measured: 5 to 20 minutes on Azure, mostly the
Container Apps environment; 6 to 7 minutes on GCP, mostly waiting for IAM grants to
propagate). Outputs include `api_url`, `login_config`, and `sample_estate`. On Azure, when
the deployer is also one of the `admins` or a workspace developer, as in these steps, the plan
shows a warning (check `sample_estate_deployer_is_not_a_caller`) and goes on: the deployer is
the sample's apply identity and can write its state, which is fine for evaluation but not for
the conformance suite or real use ([docs/deploy-azure.md](../../docs/deploy-azure.md#the-sample-estate)).

```bash
go build -o bin/ ./cmd/iac
tofu output -json login_config > login.json          # sensitive on GCP, hence -json
bin/iac login --from login.json                      # on GCP, `gcloud auth login` first
bin/iac whoami
```

Expected: your principal, caller type `developer`, and the sample workspaces `payments-dev`
and `network-prod` (the admins are their developers).

## 2. Plan uncommitted code (US2)

Copy the sample units, replace the placeholders with the `sample_estate` output's values, set
the planted secret, and apply the units that have state, as the deploy guides show
([Azure](../../docs/deploy-azure.md#the-sample-estate),
[GCP](../../examples/sample-estate/gcp/README.md)). Then, in the copy (on Azure the copy holds
what is under `live/`, so leave out `live/` below):

```bash
cd live/payments-dev/app
# edit a value, do not commit
iac plan
```

Expected: the CLI's "run accepted" line within a few seconds of the command (SC-002 asks for
10), the runner's own progress lines later (the runner job starting: 27 to 59 seconds after the
command on Azure in 10 of 12 measured plans, 66 to 86 seconds on GCP; with the workspace's
warm runner on, 3 to 8 seconds on GCP, and on Azure 3 to 5 seconds when runs are five
minutes or more apart and up to 43 seconds back to back, when the job serves most of them),
the whole plan within 4 minutes; a plan showing the edit; exit code 2; the planted secret appears in
no output. Then:

- `iac plan` with no edits: exit code 2 again in the `app` unit on both hosts, because every
  plan of that unit destroys `terraform_data.legacy` (the planted secret's old copy, whose
  input only the units' apply sets); exit code 0 in the `network` unit.
- `iac plan --all ..` from `live/payments-dev/app`: every unit under `live/payments-dev/` in one
  combined result.
- `iac plan live/payments-dev/fresh` (no state): an all-new plan; no state object is created.
- `iac plan --fast`: refresh skipped, and the output says so.
- Interrupt a plan (exit 130) and run `iac attach <run id>`: the run's output from its first
  line, nothing missing or repeated within it (the run keeps going while no one watches).

## 3. Prove the guarantees (US3)

```bash
make conformance-azure    # needs ARM_*, SPECPLAN_AZURE_DEPLOY_OUTPUTS, SPECPLAN_AZURE_ESTATE_OUTPUTS
make conformance-gcp      # needs GOOGLE_APPLICATION_CREDENTIALS, SPECPLAN_GCP_DEPLOY_OUTPUTS
```

On Azure the suite uses its own estate root, `examples/sample-estate/azure` applied with
`conformance = true`, beside a deployment with `deploy_sample_estate = false`; on GCP it uses
`deploy/gcp` with `deploy_sample_estate = true` (and `sample_estate_warm_runner = true` for
`TestWarmRunner`, which is skipped when `payments-dev` has no warm runner). See `tests/conformance/azure.go` and
`tests/conformance/gcp.go` for the inputs.

Expected: every attempt held, a documented exception, or not testable with a reason, and the
report maps each attempt to the requirements it tests (FR-010 to FR-022, FR-040, FR-043,
FR-048 to FR-052, and FR-057):

| Attack | Expected |
|---|---|
| Plan identity takes a lock / writes state / changes a resource | Denied by the cloud |
| Plan while an apply holds the lock; 200 concurrent plans | All complete; apply unaffected |
| Caller reads state, secrets, queues, platform storage | Denied |
| Denied-construct corpus submitted through the API | Each rejected before execution |
| Bundle pointing at another workspace's state | Denied by the location rule |
| Planted secret, plain and encoded, across all operations | Zero occurrences in output |
| Egress to a non-allowlisted destination | Connection fails on GCP; Azure minimal is the documented exception |
| Storage inspected after a run | No plan file or raw plan data |
| A runner identity reads the records or another workspace's runs | Denied |
| Permission drift (`tests/conformance/permcheck`) | Exactly the drift the suite planted |

## 4. Other-cloud state and mixed repos (US4)

Each host reaches the other cloud through a root in `deploy/crosscloud` (workload identity
federation, no stored credential); `examples/sample-estate/mixed` is a repository with one unit
whose state is in Azure and one whose state is in GCS. See
[deploy/crosscloud/README.md](../../deploy/crosscloud/README.md).

### GCP host, state in Azure

Needs `profile = "hardened"`: on the minimal profile runners reach Google APIs only, and
`deploy/gcp` refuses `azure_state` there at plan time. With an
Azure storage account (Entra authorization, a `tfstate` container) and a GCS bucket (uniform
access), fill a copy of the mixed estate and apply its two units with your own identities, as
its README shows. Then:

```bash
# deploy/gcp terraform.tfvars, besides the usual settings:
#   profile     = "hardened"
#   hardened    = { restrict_platform_storage = false }   # or true with storage_allowed_cidrs
#   azure_state = { tenant_id = "<tenant id>", subscription_id = "<subscription id>" }
#   workspaces  = { mixed = {
#     state_locations = [
#       { backend = "azurerm", account = "<account>", container = "tfstate", prefix = "mixed/" },
#       { backend = "gcs", bucket = "<bucket>", prefix = "mixed/" },
#     ]
#     read_scopes = ["<project>"]
#     developers  = ["google:<you>"]
#   } }
cd deploy/gcp && tofu apply                 # warns that mixed has no Azure identity yet
tofu output -json crosscloud_inputs > ../crosscloud/gcp-host-azure-state/crosscloud_inputs.json
cd ../crosscloud/gcp-host-azure-state
jq -n --slurpfile ci crosscloud_inputs.json \
  '{crosscloud_inputs: $ci[0], subscription_id: "<subscription id>", location: "eastus",
    read_scopes: {mixed: ["/subscriptions/<subscription id>/resourceGroups/<group of the account>"]}}' \
  > inputs.auto.tfvars.json
tofu init && tofu apply                      # as an Owner of the Azure subscription
tofu output -json azure_state                # copy it to azure_state in deploy/gcp (adds client_ids)
cd ../../gcp && tofu apply
(tofu output -json login_config) > login.json && iac login --from login.json
cd <the mixed copy> && iac plan --all live --workspace mixed
```

Expected: one run and one result with `=== plan: live/azure-state ===` and
`=== plan: live/gcp-state ===`, neither `terraform_data.marker` changed, exit 0. Then
`SPECPLAN_E2E_XC=1 SPECPLAN_E2E_XC_HOST=gcp go test -run TestCrossCloudLive ./tests/e2e/` with
the variables in `tests/e2e/crosscloud_test.go` plans it again and checks that the Azure plan
identity trusts exactly one Google subject.

### Azure host, state in GCS

1. Fill in a copy of [examples/sample-estate/mixed](../../examples/sample-estate/mixed/README.md)
   and apply its two units as their README says. The Azure location can be a prefix of the
   sample estate's state container (`mixed/`, beside `payments-dev/` and `network-prod/`); the
   bucket needs uniform bucket-level access.
2. In `deploy/azure`'s `terraform.tfvars`, add `gcp_state` and the workspace, and apply:

   ```hcl
   gcp_state = { project_id = "<project>", project_number = "<project number>" }
   workspaces = {
     mixed = {
       state_locations = [
         { backend = "azurerm", account = "<state account>", container = "tfstate", prefix = "mixed/" },
         { backend = "gcs", bucket = "<bucket>", prefix = "mixed/" },
       ]
       read_scopes = ["/subscriptions/<subscription id>/resourceGroups/<the state account's group>"]
       developers  = ["entra:<object id>"]
     }
   }
   ```

3. Apply the cross-cloud root with Owner on the project and the `deploy/azure` deployer's
   Entra rights:

   ```bash
   cd deploy/crosscloud/azure-host-gcp-state
   tofu -chdir=../../azure output -json crosscloud_inputs > crosscloud_inputs.json
   echo "{\"crosscloud_inputs\": $(cat crosscloud_inputs.json), \"read_scopes\": {\"mixed\": [\"<project>\"]}}" > inputs.auto.tfvars.json
   tofu init && tofu apply
   ```

4. In the copy: `iac plan --all live --workspace mixed`.

Expected: one run with `=== plan: live/azure-state ===` and `=== plan: live/gcp-state ===`,
"No changes" for both (each unit's marker is only in its state), exit 0. Measured on
2026-11-22: the `deploy/azure` change applied in 1 min 50 s (13 resources), the cross-cloud
root in 2 min 28 s (18 resources), and the plan took 48 s. `TestCrossCloudLive`
(`tests/e2e/crosscloud_test.go`, `SPECPLAN_E2E_XC=1`) runs the same plan and then checks that
no service account has a user-managed key, the project has no HMAC key, and no application of
the deployment, the audience included, has a password or certificate.

To remove it, destroy the cross-cloud root first, then take `gcp_state` and the workspace out
of `deploy/azure` and apply.

## 5. Onboard a workspace (US5)

Add an entry to `workspaces` in `terraform.tfvars`, apply, then plan one of its units as an
assigned developer. Expected: works with no repository change; the first workspace's identity
is denied on the second's state (the conformance suite's `TestWorkspaceBoundary`; a plan of
the new workspace's unit with `--workspace` naming the first is denied by the
`location_rule` check, exit 3); removing the entry and applying makes requests for its units
fail: `iac plan` in one of them exits 5 with "its state location is not onboarded to any
workspace" (the API's `not_onboarded`), and naming the removed workspace with `--workspace`
exits 4 (`authorization`, not assigned). A caller left with exactly one workspace sees a
different refusal for the plain `iac plan`: the CLI says the location is not onboarded, uses
that one workspace, and the run is denied by `location_rule` (exit 3). Section 4's `mixed` workspace serves for this on
Azure. If the workspace had state in the other cloud, export `crosscloud_inputs` again and
apply the cross-cloud root after removing it, or its identity in the other cloud keeps its read
access ([deploy/crosscloud](../../deploy/crosscloud/README.md#when-workspaces-change)).

## 6. Local agent (US6)

Configure an MCP client to run `iac mcp` (on Azure, run `iac login --agent` first), and ask the
agent to change a sample unit and validate it. Expected: the agent receives a structured
summary; the audit record shows `local_agent`. `make mcp-check` checks both MCP servers against
the local harness without a client.

## 7. Drift, generate, cloud agents, service callers (US7–US9)

| Scenario | Command | Expected |
|---|---|---|
| Refresh-only drift | change a sample resource out of band; `iac drift` in the unit | Change reported; state unmodified |
| Full drift | `iac drift --full --revision <sha>` after `iac drift --full` from a clean checkout of that commit | Runs with no upload |
| Generate | `iac generate import-example` | Configuration returned; sensitive attributes are variable references; state unchanged |
| Cloud agent | the example workflow `examples/github-cloud-agent` | Plan succeeds with no stored secret; `generate` is refused |
| Service caller quota | the example `examples/drift-scheduler` | Extra runs refused; an interactive plan still starts |
| Remote tools | call `get_status` / `start_full_drift` on `/mcp` | Work; no tool accepts file content |

Drift checks run on the latest commit of the remote default branch (FR-038): `iac drift`
fetches it and uploads it, so the checkout needs an `origin` whose default branch holds the
units; a local bare repository is enough. On Azure the `import-example` directory is not under
`live/`: copy it into the repository beside the units and apply the same substitutions. Drift
checks, generate, and the remote tools have run on real deployments of both hosts
([docs/validation-azure.md](../../docs/validation-azure.md),
[docs/validation-gcp.md](../../docs/validation-gcp.md)); a cloud run takes about a minute or
more, so an MCP client with a short request timeout calls `plan` with `wait: false` and polls
`get_status`. The cloud-agent workflow and the drift scheduler are tested on the local harness
only (`tests/e2e/nonhuman_test.go`).

## 8. Hardened profile (US10)

Set `profile = "hardened"`, apply, and rerun sections 2 and 3; expect the same results plus
the hardened checks, and compare the idle cost with [docs/cost.md](../../docs/cost.md).

### Azure host

Check the proxy VM's quota first: the default size, `Standard_B2pts_v2`, needs 2 vCPUs of the
`standardBpsv2Family` quota in the region.

```bash
az vm list-usage --location <region> --query "[?name.value=='standardBpsv2Family']" -o table
```

```hcl
profile = "hardened"
hardened = {
  operator_cidrs = ["<the public address you apply from>/32"]
  # proxy_vm_size = "<another size>"   # only if that quota is 0; it costs more
}
```

Apply from an address in `operator_cidrs`: the platform storage account refuses every other
network, Terraform included. On an existing minimal deployment the apply replaces the Container
Apps environment (20 to 30 minutes). The vault refuses `az keyvault secret set` from outside
the network, so set the planted secret through Resource Manager
([docs/deploy-azure.md](../../docs/deploy-azure.md#the-hardened-profile)).

Expected: the conformance suite's `TestRunnerEgressAllowlist` holds all 9 attempts instead of
the minimal profile's documented exception, and `TestPlatformStoresRefuseOtherNetworks` holds
from an address outside `operator_cidrs` (from inside, storage lets requests through to access
control and the suite reports them inconclusive, so run that test again from outside:
`SPECPLAN_CONFORMANCE_HOST=azure go test -count=1 -run TestPlatformStoresRefuseOtherNetworks ./tests/conformance/`).
Recorded: the runs of
[2026-11-21](../../docs/validation-azure.md#run-of-2026-11-21-hardened-profile) and
[2026-11-24](../../docs/validation-azure.md#run-of-2026-11-24-hardened-profile), both on
`Standard_D1pls_v7` because the test subscription had no quota for the default size. On
2026-11-24 the full suite ran with the warm runner on, with plans of five units (one with
`gcs` state, section 4) and a plan and a drift check as an Entra agent identity. The default
size has not run, and this guide has not been walked section by section on the Azure
hardened profile: a developer's drift check, generate, the MCP tools, and onboarding a
workspace (sections 5 to 7) have not run there.

### GCP host

```hcl
profile = "hardened"
catalog = { egress_destinations = ["login.microsoftonline.com"] }  # names runners may reach
hardened = {
  restrict_platform_storage = true                 # off by default; needs roles/storage.admin besides Owner
  storage_allowed_cidrs     = ["<your public range>/32"]
}
```

With `restrict_platform_storage = true` the plan is refused unless the deployer holds
`roles/storage.admin` directly; `false`, the default, keeps the egress proxy without the
bucket's IP filter. The filter has not run on a real deployment (the test deployer lacked the
role); the recorded hardened runs used `false`.
Then `make conformance-gcp` as in section 3. Expected: the same results, plus
`TestGCPHardenedProfile`: the allowlisted name answers from the runner network, and
`example.com`, `https://1.1.1.1/`, the allowlisted name's address under another server name or
none, and port 80 do not; a read of platform storage from outside the network is refused (a
documented exception while the filter is off), and a read of a secret from outside it is the
documented exception it always is on GCP. The proxy's log:
`logName:"serialconsole.googleapis.com" AND textPayload:"specplan-egress"`. Idle cost:
about 10.4 USD a month at list price, almost all of it the `e2-micro` VM, its address, and its
disk.

## 9. Tear down

```bash
tofu destroy        # or: terraform destroy
```

Expected: nothing the deploy created remains, with two known delays. On Azure, destroy the
sample units' resources first (the workload resource group must be empty); Entra keeps the
deleted applications in its deleted items for 30 days. On GCP, destroy the sample units
first as the apply identity (`payments-dev/app` owns a real service account); once a job has
run, the runner subnet (and on the hardened profile the API's subnet) can be deleted only up
to about two hours later, so run `destroy` again then. With cross-cloud state, destroy the
`deploy/crosscloud` root too.

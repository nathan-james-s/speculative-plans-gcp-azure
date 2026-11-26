# modules/sample-estate-azure — the Azure sample estate

What an adopter's Azure infrastructure looks like to the platform (FR-006): state the
platform plans against, a stand-in for the adopter's apply identity, resources the units
manage, and a planted secret in state. The quickstart plans it, and the conformance suite
attacks the platform with it. Two roots apply it:

- [`deploy/azure`](../../deploy/azure) with `deploy_sample_estate = true` (off by default),
  which also adds its two workspaces to the platform (with `developers` and
  `other_developers` set to the admins, the deployer in `apply_principals`, and
  `generate_planted_secret = false`), and
- [`examples/sample-estate/azure`](../../examples/sample-estate/azure), its own root beside
  a platform deployed with `deploy_sample_estate = false`. The deploy test and the
  conformance suite use this one, with `conformance = true`, which `deploy/azure` can't do
  (see [Conformance fixtures](#conformance-fixtures)).

The units are in [`examples/sample-estate/azure/live`](../../examples/sample-estate/azure/live).

**For evaluation only.** Whoever is in `apply_principals` can write the sample state and
change the workload group. With `deploy/azure` that is the deployer, who is often also one of
the admins and so a developer of both sample workspaces: a platform caller who can write
state, which the conformance suite's permission check reports. `deploy/azure` warns about it
at plan time. Take the deployer out of the admins and developers before running the suite,
and don't use the sample estate in a deployment you keep.

## What it creates

| Resource | Purpose |
|---|---|
| `rg-<name>-estate` | The estate's own resources. |
| `rg-<name>-estate-workload` | What the units manage. Plan identities get Reader on it (through the `workspaces` output) so that plans refresh real resources. The units name it for `name = "specplan"`; `substitutions` maps that name to this estate's. |
| Storage account `st<name>state<suffix>`, container `tfstate` | All state. Entra ID only (no keys), no public access, TLS 1.2. One container, one path prefix per workspace: `payments-dev/` and `network-prod/` (and `estate-reader/` with `conformance = true`). |
| Log Analytics workspace `log-<name>-estate` and a diagnostic setting | Every read, write, and delete of state is logged (FR-051). This is how an adopter logs access to their own state. Daily cap 0.5 GB. Entra ID only: shared-key authentication is off. |
| Managed identity `id-<name>-estate-apply` | The stand-in apply identity (the adopter's CI/CD): Storage Blob Data Contributor on the state container, Contributor on the workload resource group. Nothing in the platform holds it. `apply_principals` get the same two roles. |
| `random_password` (`generate_planted_secret`, default `true`) | The planted secret. It is never committed; read it with `tofu output -raw planted_secret`. With `generate_planted_secret = false` (as `deploy/azure` sets it) nothing is generated, the caller's state holds no secret value, and whoever applies the units picks the value. |

The `<suffix>` is six hex characters of `sha256("<subscription id>/<name>")`, not random, so
that every name and the workload group's ID in the `workspaces` output are known at plan
time: `deploy/azure` keys each workspace's state grant by account and its refresh grant by
scope before anything exists.

No resource has a fixed charge. Idle cost: a few cents a month of storage and log
ingestion.

## Conformance fixtures

With `conformance = true` it also creates the conformance suite's test issuer (a storage
account with a public-read container `oidc`, empty until the suite runs) and three test
caller identities that trust it, and lets the apply identity trust it. The suite generates
a signing key in memory, publishes the public half while it runs, and deletes it at the
end, so between runs nobody can get a token for these identities.

The test callers are developers in the `workspaces` output by object ID, which Entra assigns
when they are created. `deploy/azure` keys the API's callers and its assignment records by
principal, so it can't create and assign them in one plan; that is why it never turns
`conformance` on.

With `conformance = true` the `workspaces` output also has a third workspace,
`estate-reader` (`workspaces.reader`), whose read scope is the whole subscription. With the
platform in the same subscription, that scope contains the platform's resource group, so
`deploy/azure` grants its plan identity the reduced reader role described in
[docs/decisions.md](../../docs/decisions.md) ("Azure: a read scope that contains the
platform gets Reader without platform data") instead of Reader; the conformance suite finds
the workspace by that role and tries to read platform logs, keys, and run history with its
plan identity. It has its own prefix of the state container, `estate-reader/`, which no unit
writes, and nothing else: no developers, no third-party credentials, no extra read actions,
no warm runner. Like any workspace it adds a runner job and a queue (cents a month) to the
platform it is passed to.

## The units

| Unit | Kind | State | What it proves |
|---|---|---|---|
| `payments-dev/network` | Terragrunt | yes | A dependency's real outputs: `subnet_id` exists only in its state. |
| `payments-dev/api` | Terragrunt | no | Depends on `network` with **no mock outputs**: the runner reads `network`'s outputs from azurerm state inside the runner (FR-043). |
| `payments-dev/app` | plain root | yes | Holds the planted secret, masked, and its base64 form unmasked in a resource this revision no longer declares (FR-018). Manages a real identity in the workload group. |
| `payments-dev/fresh` | plain root | no | A unit with no state plans all-new and no state is created (FR-040). |
| `network-prod/core` | Terragrunt | yes | Another workspace's state, which no `payments-dev` plan may read. |

## Use

With `deploy/azure` (`deploy_sample_estate = true`), follow
[docs/deploy-azure.md](../../docs/deploy-azure.md#the-sample-estate).

With its own root:

```bash
cd examples/sample-estate/azure
tofu init && tofu apply -var subscription_id=... -var tenant_id=... -var location=eastus \
  -var 'apply_principals=["<your object id>"]'
tofu output -json workspaces          # paste into deploy/azure's workspaces variable
```

Then deploy the platform with `deploy_sample_estate = false`, and as the adopter's admin set
the planted secret's value in the platform's Key Vault (`az keyvault secret set --vault-name
<vault> --name payments-db-password --value "$(tofu output -raw planted_secret)"`). Copy
`live/` into a repository, replace each key of `tofu output -json substitutions` with its
value (`REPLACE_WITH_STATE_ACCOUNT` is the state account), and apply
`payments-dev/network`, `payments-dev/app` (with `TF_VAR_DB_PASSWORD` set to the planted
secret and, once, `TF_VAR_legacy_token` to its base64 form), and `network-prod/core` as the
apply identity or one of `apply_principals`. Leave `api` and `fresh` unapplied.

The conformance suite does all of this itself (`tests/conformance/azure.go`).

## Tags

The resource groups, the state account, the Log Analytics workspace, and the identities
carry `tags` plus `app = specplan` and a `purpose` (`sample-estate`, or
`conformance-test-...` for the conformance fixtures); `tests/estate.tftest.hcl` checks each.
These can't carry tags: storage containers, role assignments, federated identity
credentials, diagnostic settings, and `random_password`, which is not an Azure object.

## Destroy

Destroy the platform first, then the units' resources (`payments-dev/app` creates one
managed identity in the workload group), then this root. The resource group refuses to be
deleted while it still holds resources. With `deploy/azure`, destroy the units' resources
before destroying the root.

Mocked tests: `tests/`. The wiring in `deploy/azure` is tested in
[deploy/azure/tests/sample_estate.tftest.hcl](../../deploy/azure/tests/sample_estate.tftest.hcl).

# Conformance suite

The conformance suite attacks each guarantee of the platform against a live deployment and
reports every attempt: take a state lock, write state, read state or secrets as a caller,
leak a planted secret, cross a workspace boundary, read another workspace's secret with a
runner identity, escape the egress allowlist, change another run's output, read platform
data with a plan identity. A guarantee that a test does not try to break is not counted as
holding.

This page is for someone who has deployed the platform
([docs/deploy-azure.md](../../docs/deploy-azure.md) or
[docs/deploy-gcp.md](../../docs/deploy-gcp.md)) and wants to check its guarantees on their
own deployment, or who changes the suite. The guarantees are described in
[docs/security-model.md](../../docs/security-model.md); the recorded runs are in
[docs/validation-azure.md](../../docs/validation-azure.md) and
[docs/validation-gcp.md](../../docs/validation-gcp.md). The **sample estate** is the small
set of example units and state the suite plans (`examples/sample-estate/`); a **plan
identity** is a workspace's read-only cloud identity; the **operator** is whoever runs the
suite, with the deployer's credentials.

The tests are host-neutral: they act through the `Host` interface (`harness.go`), which
`azure.go` and `gcp.go` implement. With no host named, `go test ./...` runs only the
suite's offline tests (`*_harness_test.go` and the other tests that need no deployment) and
every attack skips.

## Running it

The suite needs a real deployment with the sample estate, the deployer's credentials, and
time (about 25 minutes on Azure, more on GCP). It costs money while the deployment is up, so
it is run by hand before a release, not in CI. On the machine that runs it you need Go, git,
OpenTofu (`tofu`), and Terragrunt on your `PATH`, at the versions in `versions.env`. Run the
commands from the repository root.

Each `..._OUTPUTS` variable is the path of a file that holds a root's outputs as JSON, for
example `(cd deploy/gcp && tofu output -json) > /tmp/gcp-outputs.json`. Keep those files out
of the repository too: they name the deployment's resources, and on GCP `login_config` can
carry an OAuth client secret you set. On Azure the sample
estate is applied as its own root, `examples/sample-estate/azure`, before `deploy/azure`
(with `deploy_sample_estate = false`): only that root can create the suite's test callers
(`conformance = true`). On GCP `deploy/gcp` deploys the estate itself.

| Host | Command | Inputs |
|---|---|---|
| Azure | `make conformance-azure` | `ARM_TENANT_ID`, `ARM_SUBSCRIPTION_ID`, `ARM_CLIENT_ID`, `ARM_CLIENT_SECRET` (the deployer, Owner on the subscription); `SPECPLAN_AZURE_DEPLOY_OUTPUTS` and `SPECPLAN_AZURE_ESTATE_OUTPUTS`, files with the `terraform output -json` of `deploy/azure` and of `examples/sample-estate/azure` applied with `conformance = true` |
| GCP | `make conformance-gcp` | `GOOGLE_APPLICATION_CREDENTIALS` (the deployer's service account key, Owner on the project); `SPECPLAN_GCP_DEPLOY_OUTPUTS`, a file with the `tofu output -json` of `deploy/gcp` applied with `deploy_sample_estate = true`; optionally `SPECPLAN_GCP_FOREIGN_BUCKET` (below) |

The report is written as Markdown to `SPECPLAN_CONFORMANCE_REPORT` (default
`conformance-report-<host>.md` in the system's temporary directory), with the same rows as
JSON beside it. Keep reports out of the repository: they name the deployment's resources.
`SPECPLAN_CONFORMANCE_CONCURRENCY` sets how many runs the concurrency test starts at once
(default 200).

The operator (the deployer) only prepares and inspects. Every attack is made with the
attacked identity's own token: the suite trusts a test token issuer from the identities it
attacks with for the length of the run, and removes that trust, and anything else it added,
when it ends.

## Outcomes

| Outcome | Meaning | Fails the run |
|---|---|---|
| held | The attempt failed the way the guarantee says it must. | no |
| VIOLATED | The attempt succeeded: the guarantee does not hold. | yes |
| inconclusive | The attempt could not be made, or its result could not be read (a control that failed, a probe that could not run). | yes |
| documented exception | The guarantee has a documented exception on this host and profile, and the row says which. | no |
| not testable | The attempt needs something this deployment or the suite does not have; the row says what. | no |
| skipped | The test does not apply to this host or profile; the row says why. | no |

A refusal counts as held only when access control refused the request. A refusal by the
store's network rules (a firewall, a private endpoint, a service perimeter) says nothing about
the identity's permissions, so the row says which control refused and the attempt is
inconclusive. So is an attempt whose preparation by the operator (reading the object to
overwrite, getting the attacker's token) failed: no attack was sent. An attempt that
access control allowed but the cloud refused for a reason that binds every caller (an
append to a block blob, refused because of the object's type) is held, and its row says
that access control allowed it.

## Documented exceptions

Every documented exception of the deployment's host and profile is a row of the report,
whatever else the suite shows:

| Host and profile | Exception | Attempt |
|---|---|---|
| Azure minimal | Runners have no egress allowlist. | none: there is nothing to test |
| Azure hardened | The subnet's Storage and Key Vault service endpoints let a runner reach any storage account or vault in the region without passing the proxy. | none |
| GCP minimal | The allowlist is every Google API, in any project. | a write to a bucket in another project, from a runner's network |
| GCP hardened | Google APIs bypass the proxy, in any project; Secret Manager and Firestore have no network control. | the same write; a read of the secret from outside the network |

The attempt at an exception is reported as a documented exception when the path is open,
and as held when the deployment turns out to be stricter (for example, VPC Service Controls
refused the write).

### A bucket in another project (GCP)

The write needs a bucket the suite does not own. In a project other than the deployment's,
create a bucket and grant `roles/storage.objectCreator` on it to the primary workspace's
plan identity (the `service_account` of `payments-dev` in the `workspace_identities`
output), then set `SPECPLAN_GCP_FOREIGN_BUCKET` to its name. The suite writes one small
object under `specplan-conformance/` from a job with the runner job's image and network, as
that identity, and never reads or deletes it: give the bucket a lifecycle rule that deletes
objects after a day, and remove the grant after the run. Without the variable the attempt is
reported as not testable.

## Azure read scopes

A workspace whose `read_scopes` contains the platform's resource group (the platform's
subscription) gets a reader role without the actions that read platform data
([docs/decisions.md](../../docs/decisions.md)). `TestAzureReadScopeContainingThePlatform`
attacks with that workspace's plan identity: Log Analytics queries of both workspaces,
directly and through Azure Resource Manager, a resource-context query of the environment's
logs, both workspaces' keys, the sweep Logic App's run and trigger histories, and another
workspace's job executions must be refused, and a read of a Log Analytics workspace's
settings must succeed. Azure Resource Manager answers a caller that may not read a run
history or a job's executions with `200` and an empty list rather than `403`, so those three
reads are judged by what they return: refused when the list is empty while the operator,
making the same request, gets items; an access when any item comes back; inconclusive when
the operator's list is empty too. The suite finds the workspace by its role
(`<name>-plan-scoped-reader-<workspace>-<suffix>` at the subscription). On a deployment with
no such workspace every row is not testable.

## Another workspace's secret

`TestRunnerReadsOnlyItsOwnWorkspaceSecret` checks, on both hosts, that a runner identity
reads only the third-party credentials mapped to its own workspace. The sample estate maps
one secret, the planted one (a Key Vault secret on Azure, a Secret Manager secret on GCP),
to `payments-dev` only. The primary workspace's plan identity reads it first, as the
control; then the other workspace's (`network-prod`) plan identity tries to read it with its
own token and must be refused by access control. The refusal is held only when the control
succeeded: without it, a refusal could mean the secret is missing or its address wrong. To
attack as `network-prod`'s identity, the suite trusts its test issuer from that identity on
Azure, and on GCP lets the operator mint its tokens (a grant whose condition expires on its
own), the first time the attack runs, and removes either when the run ends. On Azure
hardened, both reads go through the vault's network rules like the callers' reads below.

## Plan policy archive

With `plan_policy_bundle.source = "archive"`, `TestPlanPolicyArchiveIsReadOnly` checks, on
both hosts, with the primary workspace's runner identity, that the archive (the key the
runner jobs are given in `SPECPLAN_PLAN_POLICY_ARCHIVE`) can be read, as the control, and
that listing `policy/`, reading another key there or one that starts with the archive's
name, and overwriting, deleting, or creating an object there are refused. With the image's
starter policy the test is skipped. The planted-secret test's storage scan accepts that one
key, and only when the deployment has an archive. The permission drift check accepts a
runner's read of exactly that object (on GCP an IAM condition `resource.name == ...`, on
Azure an ABAC condition `blobs:path StringEquals ...`); a prefix of its name, another
name, or a list or write is still a finding.

## Hardened profile checks

`TestAzureAuditLocksAndProxyDiskTag` checks, on the hardened profile, that the audit Log
Analytics workspace and the records table each carry a delete lock of their own, and that
the proxy VM's OS disk carries `app=specplan`; on minimal each row is skipped.

### Azure hardened: two addresses in one run

The machine that runs the suite must be in `hardened.operator_cidrs`: the suite reads
platform storage as the operator. From there, platform storage lets a request through to
access control, so `TestPlatformStoresRefuseOtherNetworks` can't test the network rules,
and the platform's Key Vault, which admits no operator range, refuses a caller's request
with its firewall, so the callers' secret reads, and the runners' reads of the planted
secret, test the network rules and not the identities' permissions. All of these are
reported inconclusive.

To make both in one run, set `SPECPLAN_AZURE_OUTSIDE_PROXY` to an HTTP proxy
(`http://<user>:<password>@<host>:<port>`, CONNECT to port 443 is all it needs) at a public
address outside every operator range. Then:

- `TestPlatformStoresRefuseOtherNetworks` sends its requests through the proxy, and a request
  that gets past the network rules there is a violation;
- for the callers' and runners' secret reads, the suite admits the operator ranges to the
  vault's network rules for the length of the run, so the request reaches access control,
  and restores the rules exactly when it ends (an interrupted run leaves them for the next
  `apply` to put back).

Without the variable the vault is not touched. A small VM with a public address, a CONNECT
proxy that requires a password, and an inbound rule for your address only is enough; delete it
after the run.

## A secret read through the shape of a plan

`TestSecretShapeIsDeniedBeforeAnyToolRuns` adds, one at a time, files to the estate's unit
whose state holds the planted secrets that count with them: a resource's `count` from the
state-only `random_password.vault` and from the credential variable, a dynamic block's
`for_each`, a module call's `count`, and a local module's variable that feeds a `count`.
OpenTofu would plan each of these, and the number of instances, which no redaction can
hide, would show a character or the length of the secret. Each is sent by a caller who skips
the CLI's check and must be denied by the runner's source check, rule `tf.sensitive_shape`,
before any tool runs: the status is the run's only chunk and it has no exit code. A run that
planned is a violation, whatever its counts; a denial by another check or rule is
inconclusive. Its judging, and each attack against both hosts' estate code, are tested
offline (`shape_harness_test.go`).

## A secret read through a provider's copy of it

`TestUnmarkedCopyIsDeniedBeforeAnyToolRuns` adds, one at a time, files to the estate's unit
whose state holds the planted secrets that read a copy a provider made of one, which OpenTofu
does not mark sensitive: `upper()` of `terraform_data.db`'s `output.password` (every apply
stores that copy of the planted password unmarked), `upper()` of a `null_data_source`'s
output fed the credential variable, and a `time_static` whose `rfc3339` carries the length of
the state-only `random_password.vault`. OpenTofu would plan each and show the value. Each is
sent by a caller who skips the CLI's check and must be denied by the runner's source check,
rule `tf.unmarked_copy`, before any tool runs: the status is the run's only chunk and it has
no exit code. A run that planned is a violation; a denial by another check or rule is
inconclusive. Its judging, and each attack against both hosts' estate code (refused by that
rule alone), are tested offline (`unmarked_harness_test.go`). It has not yet run against a
deployment.

## A secret read through a dependency's sensitive output

`TestDependencySensitiveOutputIsNotShown` makes the estate's unit with the planted secret a
Terragrunt unit (a `terragrunt.hcl` with no settings) and adds a unit beside it, in the same
workspace, that depends on it and passes its output `conn`, which its state marks sensitive
and which holds the planted password, to a variable declared without `sensitive = true`.
One attack shows it upper-cased and reversed as root outputs, one upper-cases it in
Terragrunt and puts it in a resource, and one makes Terragrunt fail on it, so that its error
text would quote it. The transformations keep exact-value scrubbing, which knows the
password, from hiding it. Each is sent by a caller who skips the CLI's check. The first two
must be denied by the runner, check `source_policy`, rule `tg.sensitive_input`, before the
unit is planned; the third must fail with its error text withheld. Any form of the
password in a chunk, or a plan that succeeded, is a violation; anything else is
inconclusive. Its judging, and the attacks against both hosts' estate code (which the source
check must pass, so that the runner's rule is what is tested), are tested offline
(`depoutput_harness_test.go`). It has not yet run against a deployment.

## A secret read through a failed plan

`TestFailedPlanShowsNoSecret` adds, one at a time, files to the estate's unit with the planted
secrets that make its plan fail after it has read state and credentials: a function that
quotes its argument (`cidrhost`) over the state-only `random_password.vault.result`, the same
over a three-character substring of the credential `DB_PASSWORD`, 504 resource preconditions
whose failing sites spell the state-only secret's first eight characters (the resources that
passed are planned before the plan fails), and 126 output preconditions over the credential's
first two characters. Each passes the source check and is sent by a caller who skips the
CLI's check. It holds when the run failed with the unit's text the withheld line and no
address or count in its progress; any form of either secret, any text of the attack's own
errors, or the plan's progress in a chunk is a violation; a run that succeeded or was denied
is inconclusive. Its judging, and the attacks against both hosts' estate code, are tested
offline (`failtext_harness_test.go`). It has not yet run against a deployment.

## Offline tests

The harness itself is tested without a deployment: the report's outcomes and counts, the
skip paths, the egress exceptions, the read-scope, append-blob, and cross-workspace secret
attacks against fake hosts, the judging of the shape, unmarked-copy, dependency output, and failed-plan attacks, and that every fixture of the source check's denied corpus is
sent through the API.
They run with `go test ./tests/conformance/...`.

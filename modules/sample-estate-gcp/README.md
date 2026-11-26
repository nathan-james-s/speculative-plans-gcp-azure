# modules/sample-estate-gcp

The GCP sample estate's infrastructure. The units it serves are in
[examples/sample-estate/gcp](../../examples/sample-estate/gcp). `deploy/gcp` applies it
when `deploy_sample_estate = true` (off by default) and adds its two workspaces.

| Resource | Notes |
|---|---|
| State bucket `<project>-<name>-sample-state` | Uniform bucket-level access (managed folders need it), public access prevention, versioning (every write leaves a version, so a test can show a plan wrote nothing), no soft delete, `force_destroy`. The legacy reader roles are authoritative with only the apply identity, so project viewers can't read state. The name is known at plan time, because the platform keys each workspace's state grants by bucket and prefix. |
| Stand-in apply identity `<name>-sample-apply` | Plays the adopter's CI/CD. `roles/storage.objectAdmin` on the bucket (writes state, takes the lock) and a custom role on the project with `iam.serviceAccounts.create`, `get`, and `list` only (the sample unit `live/payments-dev/app` creates one service account). It can't update, disable, delete, or key any service account, so it can't touch the platform's own. No key. |
| `apply_impersonators` | Members given `roles/iam.serviceAccountTokenCreator` on the apply identity (and on the test callers), to apply the units as it. |
| Test callers (`conformance = true`) `<name>-cf-caller`, `<name>-cf-other`, `<name>-cf-unassigned` | The conformance suite's callers. No role anywhere and no key; only `apply_impersonators` may obtain tokens for them. |

Nothing is granted to a platform identity here. The bucket holds two workspaces' state
under `payments-dev/` and `network-prod/`; each workspace's plan identity gets read
access to its own prefix from [modules/gcp-workspace](../gcp-workspace), which makes this
bucket the shared-bucket case of spec US5 scenario 3.

Outputs:

- `workspaces`: `payments-dev` and `network-prod` in the shape of `deploy/gcp`'s
  `workspaces` variable. `developers` are this module's `developers` plus, with
  `conformance`, the test callers (`caller` and `other` in `payments-dev`, `other` in
  `network-prod`; `unassigned` nowhere). `payments-dev` maps `TF_VAR_DB_PASSWORD` to the
  secret `<name>-sample-db-password`, whose container the platform root creates.
- `state_locations`, `bucket`, `apply_service_account`, `substitutions` (the example's
  placeholders and their values), `planted_secret` (the secret, variable, unit, and
  state object), and `conformance` (the test callers' emails, or `null`).

The module creates no secret value: the planted secret's value is added to Secret
Manager by whoever applies the units (the conformance suite generates a random one).

The apply identity's role is granted on the whole project, which also holds the
platform's service accounts, and IAM conditions can't narrow service account permissions
by name. So it can create the sample unit's service account but not change or delete it:
destroying `live/payments-dev/app` as the apply identity fails on the service account.
Delete `specplan-sample-app` yourself (`gcloud iam service-accounts delete
specplan-sample-app@<project>.iam.gserviceaccount.com`, as a project Owner) when you
remove the sample estate.

Labels: the state bucket carries the root's labels plus `component = sample-estate`. These
types cannot carry labels and are not labelled: the service accounts, the custom role, and
the IAM members and bindings.

The planted secret is mapped to a `TF_VAR_` name on purpose: the conformance suite checks
that redaction scrubs it from plan output. `deploy/gcp`'s plan-time warning about `TF_VAR_`
credentials therefore covers the adopter's workspaces only.

Access logging for the bucket comes from the Data Access audit configuration the platform
root turns on for Cloud Storage in the project.

Mocked tests: `tests/`. The root's wiring is tested in
[deploy/gcp/tests/sample_estate.tftest.hcl](../../deploy/gcp/tests/sample_estate.tftest.hcl).

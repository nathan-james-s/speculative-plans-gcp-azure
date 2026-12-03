# Sample estate for the GCP host

Infrastructure code to plan against a GCP-hosted platform. Its state bucket, workspaces,
and stand-in apply identity come from
[modules/sample-estate-gcp](../../../modules/sample-estate-gcp), which `deploy/gcp`
applies with `deploy_sample_estate = true` (off by default). The layout is the same as the
Azure estate's, so the conformance suite runs the same tests on both hosts.

| Unit | Kind | State | What it shows |
|---|---|---|---|
| `live/payments-dev/network` | Terragrunt | `payments-dev/network` | A unit with state whose output (`subnet_id`, random at apply) exists only in state. |
| `live/payments-dev/api` | Terragrunt | none | Depends on `network` in the same workspace with **no mock outputs** (FR-043): its plan must read `subnet_id` from real state, without a lock. |
| `live/payments-dev/app` | plain OpenTofu | `payments-dev/app` | The planted secret: `DB_PASSWORD`, loaded by the runner from Secret Manager, is in state under a mask (`terraform_data.db`) and, from an older revision, base64-encoded without one (`terraform_data.legacy`, destroyed by every plan). Also a real service account, refreshed with the plan-reader role. |
| `live/payments-dev/fresh` | plain OpenTofu | none, never applied | Planned on an empty local backend inside the run; no state is created. |
| `live/network-prod/core` | Terragrunt | `network-prod/core` | State of the second workspace in the same bucket (spec US5 scenarios 2 and 3). Its `vpc_id` must never appear in a `payments-dev` output. |

`import-example`, outside `live/`, is a plain OpenTofu root with no state and one `import`
block for a `terraform_data` resource: `iac generate import-example` returns its configuration
(spec US8) without importing anything. A plain `plan` of it fails, since the import has no
configuration, which is why it is not under `live/`.

Providers are pinned to the exact versions in the runner image's mirror
(`images/runner/providers.hcl`): runners can't download any other version.

## Use it

You need a GCP deployment applied with `deploy_sample_estate = true` and real images, the
CLI signed in ([docs/deploy-gcp.md](../../../docs/deploy-gcp.md#sign-in)), and `tofu`,
`terragrunt`, `git`, and `gcloud` on this machine, with gcloud signed in as the deployer and
set to the deployment's project. The commands start at the repository root.

The files hold two placeholders, `SAMPLE_STATE_BUCKET` and `SAMPLE_PROJECT_ID`, because a
bucket name is global and backend settings must be literals. Their values are in the
`substitutions` of deploy/gcp's `sample_estate` output:

```bash
cp -R examples/sample-estate/gcp /tmp/estate && cd /tmp/estate
grep -rl SAMPLE_ . | xargs sed -i.bak -e "s/SAMPLE_STATE_BUCKET/<bucket>/g" -e "s/SAMPLE_PROJECT_ID/<project>/g"
find . -name '*.bak' -delete && git init -q && git add -A && git commit -qm estate
```

Pick a password, store it as the planted secret, and apply the three units with state as
the stand-in apply identity, the way CI/CD would (deploy/gcp lets the deployer act as
it):

```bash
PW='<a password you pick>'   # <name> below is the deployment's name, specplan by default
printf %s "$PW" | gcloud secrets versions add <name>-sample-db-password --data-file=-
export GOOGLE_IMPERSONATE_SERVICE_ACCOUNT=<sample_estate.apply_service_account>
export GOOGLE_BACKEND_IMPERSONATE_SERVICE_ACCOUNT=$GOOGLE_IMPERSONATE_SERVICE_ACCOUNT
(cd live/payments-dev/network && terragrunt run -- apply)
(cd live/payments-dev/app && tofu init && TF_VAR_DB_PASSWORD="$PW" TF_VAR_legacy_token="$(printf %s "$PW" | base64)" tofu apply)
(cd live/network-prod/core && terragrunt run -- apply)
```

Then plan with the CLI as one of the `admins` (developers of both sample workspaces):

```bash
iac plan live/payments-dev/fresh
iac plan live/network-prod/core
```

`make conformance-gcp` does all of this itself and attacks every guarantee; the results
are in [docs/validation-gcp.md](../../../docs/validation-gcp.md).

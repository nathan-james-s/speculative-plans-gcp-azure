# Working in this repository

A self-hosted platform for read-only OpenTofu/Terragrunt speculative plans, hosted on Azure or
GCP. Read these before changing anything:

- `.specify/memory/constitution.md` — the non-negotiable principles.
- `specs/001-speculative-plan-platform/` — `spec.md`, `plan.md`, `research.md`,
  `data-model.md`, `contracts/`, `tasks.md`.

## Rules

- **Commits**: use the repository owner's git config only. Never add a `Co-Authored-By` line
  or any other AI attribution to a commit message or pull request. Do not push, and do not
  open pull requests, unless the owner asks.
- **Frozen files**: do not change `specs/**/contracts/`, `internal/model/`,
  `internal/cloud/iface/`, `internal/sourcecheck/api.go`, `internal/locate/api.go`, or
  `.specify/memory/constitution.md` on your own. If one is wrong or missing something, stop
  and tell the maintainer (or the session coordinating the work) what you need and why.
- **Task list**: do not edit `tasks.md`. Report which task IDs you finished.
- **Stay in your directories**: each workstream in `plan.md` owns specific directories. Do
  not edit another workstream's files. Shared files you may touch: `go.mod`, `go.sum`, and
  additive lines in `Makefile` and `versions.env`.
- **Tool versions** come from `versions.env`. Do not pin a version anywhere else.
- **Before reporting done**: `go build ./...`, `go test -race ./...`, `make lint`, and for
  infrastructure `make tf-validate`, must pass. Say plainly what you could not verify.
- **Tests are part of the task** (constitution Principle VII). A guarantee without a test that
  tries to break it is not done.
- **The repository is public.** `README.md` and `docs/` are written for adopters: no task IDs,
  workstream names, or notes about who builds what (those belong in `specs/`), and nothing
  from a real account (IDs, host names, resource names, other applications in a tenant).
  Security-versus-cost defaults are recorded in `docs/decisions.md`.

## Cloud accounts

Real Azure and GCP accounts may be provided for spikes and integration tests. Only work on
the Azure host or the GCP host uses them. Which subscription and project they are, and where
their credentials live, is machine-local: it is kept in an untracked file outside the
repository (or in `CLAUDE.local.md`, which must never be committed), never in this file.

- Azure: load the deployer's `ARM_*` variables from that local env file
  (`set -a; . <local azure env file>; set +a`), and point the Azure CLI at a dedicated
  configuration directory with `AZURE_CONFIG_DIR`.
- GCP: set `GOOGLE_APPLICATION_CREDENTIALS` to the deployer's credential file and
  `CLOUDSDK_CONFIG` to a dedicated gcloud configuration directory, both outside the
  repository. The project ID comes from the same local note.
- Never print, copy, commit, or log the contents of those files, and never write a
  subscription ID, tenant ID, project ID or number, account name, or local path from them
  into a tracked file: use `<subscription id>`, `<project>`, and similar placeholders. Never
  use the owner's personal `az` or `gcloud` login (the default config directories).
- Stay inside the one subscription and the one project. Create nothing at tenant,
  management-group, organization, or folder level.
- Idle cost must stay under 50 USD a month per host. Before creating anything with a fixed
  hourly or monthly charge, check its price. Tag or label everything `app=specplan`, and
  destroy spike resources when the spike is recorded.
- Keep Terraform state for experiments out of the repository (`*.tfstate` is ignored).

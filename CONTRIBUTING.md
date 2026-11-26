# Contributing

Thank you for helping. Report a vulnerability privately as [SECURITY.md](SECURITY.md) says,
never in a public issue.

## Before you change anything

- Read the [constitution](.specify/memory/constitution.md). Its principles are not
  negotiable: plan identities are read-only by their roles, callers never see state or
  secrets, submitted code is untrusted, and each workspace has one identity. A change that
  weakens one of them will not be accepted.
- Read the [specification](specs/001-speculative-plan-platform/): `spec.md` for what the
  platform must do, `plan.md` for how it is built, and `contracts/` for the interfaces between
  its parts. A change to a contract, to `internal/model/`, or to `internal/cloud/iface/` changes
  what other parts rely on: say so in the pull request and update the specification with it.
- Defaults that trade security for cost or convenience are recorded in
  [docs/decisions.md](docs/decisions.md), each with why, what it costs, and how to change it.
  A change to such a default, or a new one, adds or updates its entry there.
- Amendments to the constitution are made by pull request, with the reason and a new version
  number, as its Governance section says.

## Build and test

You need Go, OpenTofu, Terragrunt, conftest, and gitleaks at the versions in
[`versions.env`](versions.env), and Terraform for the infrastructure checks. Tool versions are
pinned there and nowhere else; a test fails on a version written anywhere else.

```bash
go build ./...
SPECPLAN_REQUIRE_TOOLS=1 go test -race ./...   # fails, not skips, when a tool is missing
make lint
make tf-validate    # every root, with Terraform and with OpenTofu
make tf-test        # the offline Terraform tests, with both tools
make policy-test    # the starter plan policy
make e2e-local      # the local end-to-end suite
```

All of these must pass before a pull request is merged; CI runs them too. Say plainly in the
pull request what you could not run.

## What a change needs

- **Tests.** A guarantee without a test that tries to break it is not done (constitution
  Principle VII). A change to identities, roles, policies, egress, or redaction also needs the
  conformance tests it affects (`tests/conformance/`), which run against a real deployment;
  say in the pull request whether you ran them, on which host and profile.
- **Both hosts and both tools.** A capability works on Azure and on GCP, or the gap is
  recorded in the specification with a reason. Infrastructure code works with Terraform and
  with OpenTofu.
- **No secrets or account identifiers.** Commit no credential, subscription, tenant, or
  project ID, account or resource name from a real account, or local path. Use placeholders
  such as `<subscription id>` and `<project>`.
- **Documentation for adopters.** `README.md` and `docs/` are written for the people who
  deploy the platform: what it does, how to use it, and what it does not do. Keep notes about
  how the work was organised out of them.
- **Changes to security-relevant paths** (`deploy/`, `modules/`, `images/`, `policies/`, the
  source check, redaction, authentication, authorization, and the runner) need review by a
  code owner ([`.github/CODEOWNERS`](.github/CODEOWNERS)).

## License

By contributing you agree that your contribution is licensed under the Apache License 2.0
([LICENSE](LICENSE)).

# Security policy

## Reporting a vulnerability

Report vulnerabilities privately, through GitHub's private vulnerability reporting: open
this repository's **Security** tab and choose **Report a vulnerability**. Do not open a public
issue, pull request, or discussion for a vulnerability.

Include what you found, the commit or release it applies to, the host (Azure or GCP) and
profile (`minimal` or `hardened`) if it matters, and the steps that show it. A proof against
the local harness (`make dev-sample`) or a deployment of your own is welcome; do not test
against a deployment you do not own.

You will get an answer in the advisory. Fixes are made on the default branch and released
in the next version; the advisory is published once a fix is available.

## Supported versions

The latest release is supported. Fixes are made on the default branch and reach a release
with the next version; `v0.1.0`, the first, is a pre-release.

## In scope

Anything that breaks a guarantee the platform makes
([docs/security-model.md](docs/security-model.md)), in the code of this repository: the Plan
API, the runner, the `iac` CLI and its MCP server, the source check, redaction, the
deployment roots and modules under `deploy/` and `modules/`, the images built from `images/`,
and the starter plan policy. For example:

- a plan identity that can take a state lock, write state, or change a resource;
- a caller who can read state, a secret, or platform storage, or see another caller's run;
- submitted code that runs a command, reads outside its bundle, reaches the network, or
  changes credentials or endpoints, past the source check;
- a secret the runner loaded, or a value marked sensitive, that reaches a caller;
- one workspace's runner or identity reaching another workspace's state, code, or output;
- a runner reaching a destination its profile's egress allowlist does not allow, beyond the
  documented exceptions;
- a request that is not authenticated, or not authorized for its workspace, operation, and
  caller type, and is acted on;
- a deployment that creates a key, client secret, or other long-lived credential for a
  platform identity, or a role above the subscription or project.

## Out of scope

- The exceptions and limits the documentation already states and accepts
  ([docs/decisions.md](docs/decisions.md), [docs/security-model.md](docs/security-model.md)),
  unless you can go beyond what they describe.
- Vulnerabilities in OpenTofu, Terragrunt, conftest, gitleaks, the providers, or the cloud
  services themselves: report those to their maintainers. Tell us if the platform makes one
  worse.
- A deployment whose operators changed the platform's code or defaults in a way the
  documentation warns against.
- Attacks that need a role on the platform's own subscription or project (Owner,
  Contributor, or the deployer's rights): those people can change the platform itself.
- Volume of refused requests within the documented rate limits.

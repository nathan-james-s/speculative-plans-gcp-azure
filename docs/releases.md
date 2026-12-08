# Release images

For anyone deploying the platform who wants to know which images to run, and for
maintainers who cut a release. The platform runs two container images: `planapi` (the Plan
API) and `runner` (the job that runs each plan). Read the [README](../README.md) first; the
deploy guides ([Azure](deploy-azure.md#images), [GCP](deploy-gcp.md#images)) say where the
`images` variable goes.

The project publishes release images so that adopters do not have to build anything. **The
first release, `v0.1.0`, is a pre-release** (2026-12-08): its images and binaries are built,
scanned, attested, and signed like any release, but no real deployment has run them yet
([How far this is tested](#how-far-this-is-tested)). You can also build the images yourself
([operations.md](operations.md#custom-images)); everything below about using them applies to
your own images too, except the verification step.

## What a release contains

A release is made by [`.github/workflows/release.yml`](../.github/workflows/release.yml) when a
version tag (`v*`) is pushed on a commit of the default branch:

| Artifact | Where | Notes |
|---|---|---|
| Plan API image | `ghcr.io/<owner>/<repository>/planapi` | `linux/amd64`, tagged with the version |
| Runner image | `ghcr.io/<owner>/<repository>/runner` | `linux/amd64`, tagged with the version; OpenTofu, Terragrunt, conftest, gitleaks, the provider mirror, and the starter plan policy at the versions in `versions.env` and `images/runner/providers.hcl` |
| `iac` CLI | the GitHub release | macOS (arm64, amd64), Linux (amd64, arm64), Windows (amd64), with `SHA256SUMS` |

Before anything is published the workflow builds and tests the tagged commit. Each image is
pushed by digest only, scanned for critical vulnerabilities (any critical finding, fixed
upstream or not, stops the release, except the ones listed in
[`.trivyignore.yaml`](../.trivyignore.yaml), each for one file, with its reason and an expiry
date; see [decisions.md](decisions.md#scan-exceptions-in-a-release)), given a build
provenance attestation, and signed with
Sigstore keyless signing; only then does the version tag point at it. The CLI binaries get a
provenance attestation too. The release notes list both image digests.

## Verify an image

Use the digests from the release notes. Both checks need nothing from you but the public
transparency log:

```bash
gh attestation verify oci://ghcr.io/<owner>/<repository>/runner@sha256:<digest> \
  --repo <owner>/<repository>

cosign verify ghcr.io/<owner>/<repository>/runner@sha256:<digest> \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity "https://github.com/<owner>/<repository>/.github/workflows/release.yml@refs/tags/<version>"
```

Do the same for `planapi`. For the CLI, check the binary against `SHA256SUMS` and run
`gh attestation verify <file> --repo <owner>/<repository>`.

## Use them on Azure

Container Apps pulls public images from `ghcr.io` anonymously, so the digests can go straight
into `images`:

```hcl
images = {
  planapi = "ghcr.io/<owner>/<repository>/planapi@sha256:<digest>"
  runner  = "ghcr.io/<owner>/<repository>/runner@sha256:<digest>"
}
```

The roots refuse a tag; always use the digest. Two ways to keep a copy in your subscription,
so a deleted or unreachable upstream image does not stop the platform:

- `image_mirror = true`, with `images` as above: the root creates an Azure Container Registry
  (Basic) with an artifact cache rule per image, and the platform pulls
  `<registry>.azurecr.io/mirror/<image>@<same digest>` with its managed identities. Fixed
  charge about 5.07 USD a month. See [deploy-azure.md](deploy-azure.md#the-image-mirror).
- Copy the images to a registry you own and set `image_registry`. Copy by digest so the digest
  does not change, for example
  `docker buildx imagetools create --tag <registry>.azurecr.io/specplan/runner:<version> ghcr.io/<owner>/<repository>/runner@sha256:<digest>`.

## Use them on GCP

**Cloud Run cannot pull from `ghcr.io`.** It pulls from Artifact Registry, Container Registry
(`gcr.io`), and Docker Hub only. Two ways to run the release images:

- `image_mirror = true` (recommended), with `images` pointing at `ghcr.io` as on Azure. The root
  creates an Artifact Registry **remote repository** for `ghcr.io` (`<name>-mirror-ghcr-io`) in
  the project, and Cloud Run runs
  `<region>-docker.pkg.dev/<project>/<name>-mirror-ghcr-io/<owner>/<repository>/<image>@<same digest>`.
  The repository fetches each image from `ghcr.io` anonymously on first pull and keeps it.
  Nothing is pushed, no credential is stored, and there is no fixed charge (storage above the
  0.5 GB free tier is about 0.10 USD per GB a month). Cloud Run pulls with its own service
  agent, which can read Artifact Registry in its own project, so no grant is needed. See
  [deploy-gcp.md](deploy-gcp.md#the-image-mirror).
- Copy the images to an Artifact Registry repository in the project by digest
  (`docker buildx imagetools create --tag <region>-docker.pkg.dev/<project>/<repository>/runner:<version> ghcr.io/<owner>/<repository>/runner@sha256:<digest>`)
  and set `images` to the copies, by the same digest.

With `image_mirror = false`, the root refuses at plan time any image on a registry Cloud Run
can't pull from (anything but Artifact Registry, `gcr.io`, and Docker Hub, so `ghcr.io` among
them), and says to set `image_mirror = true` or copy the images, instead of failing late in the
apply when Cloud Run creates the service.

The `images_are_placeholders` output, on both hosts, is `true` while the default placeholders
are deployed.

## How far this is tested

The release workflow ran for `v0.1.0`: it tested the tagged commit, built both images, scanned
them, attested and signed them, and published the `iac` binaries with their checksums. The
binaries were checked against `SHA256SUMS`, and one binary's provenance was verified with
`gh attestation verify`. The image signatures and image attestations were not verified
afterwards, and the runner image was released with one scan exception
([decisions.md](decisions.md#scan-exceptions-in-a-release)).

No real deployment has run the release images. Every real deployment so far used images built
from source and pushed to a registry in the same account
([validation-azure.md](validation-azure.md), [validation-gcp.md](validation-gcp.md)). The
image mirror on both hosts is validated offline only, with mocked providers: whether the
Azure cache and the GCP remote repository serve the images to Container Apps and Cloud Run
has not been tried on a real deployment.

## Making a release (maintainers)

1. Once: create an environment named `release` in the repository settings, with the protection
   you want (required reviewers, and "Selected tags" limited to `v*`). The images job runs in
   it, so nothing is pushed until the environment allows the run.
2. Tag a commit of the default branch with a version and push the tag. The workflow refuses a
   tag on any other commit. On a repository owned by a personal account, the repository must
   be public: GitHub refuses a provenance attestation for such a repository while it is
   private, and the images job stops there.
3. The workflow publishes an ordinary release. To publish a pre-release, mark it afterwards:
   `gh release edit <version> --prerelease`.
4. After the first release, set the visibility of the `planapi` and `runner` packages to
   public in their package settings: GitHub creates a new package as private, and adopters
   could not pull it.
5. If the image scan stops the release on a finding you accept, record the exception in
   [`.trivyignore.yaml`](../.trivyignore.yaml) for one file, with a reason and an expiry
   date, and in [decisions.md](decisions.md#scan-exceptions-in-a-release); then tag again.

The workflow uses only the job's `GITHUB_TOKEN` and GitHub's OIDC token for signing; it needs
no stored secret.

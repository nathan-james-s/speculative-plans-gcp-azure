# syntax=docker/dockerfile:1
#
# Runner image: the runner entrypoint, pinned OpenTofu, Terragrunt, conftest, and
# gitleaks, a provider filesystem mirror generated from providers.hcl, and the
# starter plan policy.
#
# Tool versions, their SHA-256 pins, and base images come from versions.env through
# build arguments (`make images`, `images/runner/smoke.sh`, CI, the release
# workflow). Nothing is pinned here and there are no defaults, so a build that
# forgets one fails instead of drifting from versions.env. Provider packages are
# pinned by SHA-256 in providers.lock.hcl. Build from the repository root with
# `make images`.
#
# The entrypoint runs as root only so it can start untrusted tools as the
# non-root `tool` user (uid 10001), which can't write the tools, the mirror, the
# platform CLI configuration, or the policy. See contracts/runner.md.
#
# Licence texts are in /usr/share/licenses/specplan: this repository's LICENSE
# and NOTICE, the Go standard library's licence (go/), each linked Go module's
# (go-modules/, listed in go-modules.txt), and OpenTofu's, Terragrunt's,
# conftest's, and gitleaks' (tools/). git's is Debian's
# /usr/share/doc/git/copyright. The build fails if any of them is missing;
# images/runner/smoke.sh checks them in the built image.

ARG GO_IMAGE
ARG BASE_IMAGE

FROM ${GO_IMAGE} AS build
# Optional Go build tags; the release image sets none.
ARG GO_TAGS=""
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -tags "${GO_TAGS}" -ldflags="-s -w" -o /out/runner ./cmd/runner
# The licences of the standard library and of every module linked into the
# runner, from the module cache; fails if one has none.
COPY images/go-licenses.sh /usr/local/bin/go-licenses.sh
RUN CGO_ENABLED=0 sh /usr/local/bin/go-licenses.sh ./cmd/runner /out/licenses "${GO_TAGS}"

FROM ${BASE_IMAGE} AS tools
ARG TARGETARCH
ARG OPENTOFU_VERSION
ARG TERRAGRUNT_VERSION
ARG CONFTEST_VERSION
ARG GITLEAKS_VERSION
# The SHA-256 of each download, from versions.env. The build checks each
# download against its pin here, and against the checksum file published with
# the release, so a release asset replaced after it was pinned fails the build.
ARG OPENTOFU_SHA256_LINUX_AMD64
ARG OPENTOFU_SHA256_LINUX_ARM64
ARG TERRAGRUNT_SHA256_LINUX_AMD64
ARG TERRAGRUNT_SHA256_LINUX_ARM64
ARG CONFTEST_SHA256_LINUX_AMD64
ARG CONFTEST_SHA256_LINUX_ARM64
ARG GITLEAKS_SHA256_LINUX_AMD64
ARG GITLEAKS_SHA256_LINUX_ARM64
# Terragrunt's release has no archive with its licence, so the licence is
# fetched from its repository at the version's tag and checked against this pin.
ARG TERRAGRUNT_LICENSE_SHA256
# Fail early, with a clear message, when a build argument is missing.
RUN : "${OPENTOFU_VERSION:?build argument not set: build with make images}" \
      "${TERRAGRUNT_VERSION:?build argument not set: build with make images}" \
      "${CONFTEST_VERSION:?build argument not set: build with make images}" \
      "${GITLEAKS_VERSION:?build argument not set: build with make images}" \
      "${TERRAGRUNT_LICENSE_SHA256:?build argument not set: build with make images}"
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl unzip \
 && rm -rf /var/lib/apt/lists/*
WORKDIR /dl
# check <file> <published checksum file> <pin from versions.env>
RUN set -eu; \
    case "${TARGETARCH}" in \
      amd64) ct=x86_64; gl=x64; \
             pin_tofu=${OPENTOFU_SHA256_LINUX_AMD64:-}; pin_tg=${TERRAGRUNT_SHA256_LINUX_AMD64:-}; \
             pin_ct=${CONFTEST_SHA256_LINUX_AMD64:-}; pin_gl=${GITLEAKS_SHA256_LINUX_AMD64:-} ;; \
      arm64) ct=arm64; gl=arm64; \
             pin_tofu=${OPENTOFU_SHA256_LINUX_ARM64:-}; pin_tg=${TERRAGRUNT_SHA256_LINUX_ARM64:-}; \
             pin_ct=${CONFTEST_SHA256_LINUX_ARM64:-}; pin_gl=${GITLEAKS_SHA256_LINUX_ARM64:-} ;; \
      *) echo "unsupported architecture ${TARGETARCH}"; exit 1 ;; \
    esac; \
    gh=https://github.com; \
    fetch() { curl -fsSL --retry 3 -o "$2" "$1"; }; \
    check() { \
      [ -n "$3" ] || { echo "$1: no SHA-256 for linux/${TARGETARCH} in versions.env; build with make images" >&2; exit 1; }; \
      published=$(awk -v f="$1" '{ n = $2; sub(/^\*/, "", n); if (n == f) print $1 }' "$2"); \
      [ "$(printf '%s\n' "$published" | grep -c .)" -eq 1 ] || { echo "$1: not listed exactly once in $2" >&2; exit 1; }; \
      [ "$published" = "$3" ] || { echo "$1: the release's checksum file says $published, versions.env says $3" >&2; exit 1; }; \
      printf '%s  %s\n' "$3" "$1" | sha256sum -c -; \
    }; \
    \
    mkdir -p /licenses/opentofu /licenses/terragrunt /licenses/conftest /licenses/gitleaks; \
    \
    f=tofu_${OPENTOFU_VERSION}_linux_${TARGETARCH}.zip; \
    fetch $gh/opentofu/opentofu/releases/download/v${OPENTOFU_VERSION}/$f $f; \
    fetch $gh/opentofu/opentofu/releases/download/v${OPENTOFU_VERSION}/tofu_${OPENTOFU_VERSION}_SHA256SUMS tofu.sums; \
    check $f tofu.sums "$pin_tofu"; unzip -q $f tofu -d /out; unzip -q $f LICENSE -d /licenses/opentofu; \
    \
    f=terragrunt_linux_${TARGETARCH}; \
    fetch $gh/gruntwork-io/terragrunt/releases/download/v${TERRAGRUNT_VERSION}/$f $f; \
    fetch $gh/gruntwork-io/terragrunt/releases/download/v${TERRAGRUNT_VERSION}/SHA256SUMS tg.sums; \
    check $f tg.sums "$pin_tg"; install -m 0755 $f /out/terragrunt; \
    fetch https://raw.githubusercontent.com/gruntwork-io/terragrunt/v${TERRAGRUNT_VERSION}/LICENSE.txt /licenses/terragrunt/LICENSE.txt; \
    printf '%s  %s\n' "${TERRAGRUNT_LICENSE_SHA256}" /licenses/terragrunt/LICENSE.txt | sha256sum -c - \
      || { echo "Terragrunt's LICENSE.txt at v${TERRAGRUNT_VERSION} does not match TERRAGRUNT_LICENSE_SHA256 in versions.env" >&2; exit 1; }; \
    \
    f=conftest_${CONFTEST_VERSION}_Linux_${ct}.tar.gz; \
    fetch $gh/open-policy-agent/conftest/releases/download/v${CONFTEST_VERSION}/$f $f; \
    fetch $gh/open-policy-agent/conftest/releases/download/v${CONFTEST_VERSION}/checksums.txt ct.sums; \
    check $f ct.sums "$pin_ct"; tar -xzf $f -C /out conftest; tar -xzf $f -C /licenses/conftest LICENSE; \
    \
    f=gitleaks_${GITLEAKS_VERSION}_linux_${gl}.tar.gz; \
    fetch $gh/gitleaks/gitleaks/releases/download/v${GITLEAKS_VERSION}/$f $f; \
    fetch $gh/gitleaks/gitleaks/releases/download/v${GITLEAKS_VERSION}/gitleaks_${GITLEAKS_VERSION}_checksums.txt gl.sums; \
    check $f gl.sums "$pin_gl"; tar -xzf $f -C /out gitleaks; tar -xzf $f -C /licenses/gitleaks LICENSE; \
    \
    for l in opentofu/LICENSE terragrunt/LICENSE.txt conftest/LICENSE gitleaks/LICENSE; do \
      [ -s /licenses/$l ] || { echo "licence file $l is missing or empty" >&2; exit 1; }; \
    done; \
    chmod 0644 /licenses/*/*; \
    chmod 0755 /out/*; /out/tofu version; /out/terragrunt --version; /out/conftest --version; /out/gitleaks version

# The provider mirror, generated from providers.hcl for this image's platform.
# Each provider package must match a SHA-256 pinned in providers.lock.hcl.
FROM tools AS mirror
ARG TARGETARCH
COPY images/runner/providers.hcl images/runner/providers.lock.hcl images/runner/mirror.sh /providers/
RUN TOFU=/out/tofu PLATFORM=linux_${TARGETARCH} sh /providers/mirror.sh /mirror

FROM ${BASE_IMAGE}
# ca-certificates for cloud APIs; git for Terragrunt's repository functions.
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates git \
 && rm -rf /var/lib/apt/lists/* \
 && groupadd --gid 10001 tool \
 && useradd --uid 10001 --gid 10001 --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin tool
COPY --from=tools --chown=root:root --chmod=0755 /out/tofu /out/terragrunt /out/conftest /out/gitleaks /usr/local/bin/
COPY --from=mirror --chown=root:root /mirror /opt/specplan/providers
COPY --chown=root:root policies/plan /opt/specplan/policies/plan
COPY --from=build --chown=root:root --chmod=0755 /out/runner /usr/local/bin/runner
COPY --chown=root:root LICENSE NOTICE /usr/share/licenses/specplan/
COPY --from=build --chown=root:root /out/licenses/ /usr/share/licenses/specplan/
COPY --from=tools --chown=root:root /licenses/ /usr/share/licenses/specplan/tools/
# The tool user runs conftest and OpenTofu, so it must be able to read the policy
# and the mirror whatever modes the build context had, and must not be able to
# change them. The build fails if it can't read the policy or can write it.
RUN chmod -R a+rX,go-w /opt/specplan && rm -f /opt/specplan/policies/plan/*_test.rego \
 && setpriv --reuid 10001 --regid 10001 --clear-groups sh -c ' \
      [ -n "$(find /opt/specplan/policies/plan -name "*.rego" -type f)" ] \
      && find /opt/specplan/policies/plan -name "*.rego" -type f -exec cat {} + >/dev/null \
      && ! ( : > /opt/specplan/policies/plan/planted.rego ) 2>/dev/null \
      && ! ( : > /opt/specplan/providers/planted ) 2>/dev/null' \
    || { echo "the tool user must be able to read, and not write, /opt/specplan" >&2; exit 1; } \
 && chmod -R a+rX,go-w /usr/share/licenses/specplan \
 && for f in LICENSE NOTICE go/LICENSE go-modules.txt tools/opentofu/LICENSE tools/terragrunt/LICENSE.txt \
             tools/conftest/LICENSE tools/gitleaks/LICENSE; do \
      [ -s "/usr/share/licenses/specplan/$f" ] || { echo "licence file $f is missing from the image" >&2; exit 1; }; \
    done \
 && { [ -s /usr/share/doc/git/copyright ] || { echo "git's licence (/usr/share/doc/git/copyright) is missing from the image" >&2; exit 1; }; } \
 && for t in cmp cp; do \
      command -v "$t" >/dev/null || { echo "$t is missing from the image; the runner's stand-in for OpenTofu uses it" >&2; exit 1; }; \
    done
ENV SPECPLAN_TOOL_UID=10001 \
    SPECPLAN_TOOL_GID=10001 \
    SPECPLAN_PROVIDER_MIRROR=/opt/specplan/providers \
    SPECPLAN_PLAN_POLICY_DIR=/opt/specplan/policies/plan
USER root
WORKDIR /
ENTRYPOINT ["/usr/local/bin/runner"]

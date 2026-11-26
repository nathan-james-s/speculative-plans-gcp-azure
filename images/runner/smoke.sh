#!/bin/sh
# Smoke test of the runner image: builds the image, then plans images/runner/smoke
# inside it with no network, a read-only root filesystem, and the memory host.
# It proves the pinned tools run, providers come only from the image's mirror, the
# tool user can plan and can evaluate the image's plan policy (conftest runs as
# that user), and a planted secret never appears in any chunk. It also
# builds the Plan API image and checks that both images carry the licence texts
# of what they contain.
#
# Run from the repository root: sh images/runner/smoke.sh
set -eu

. ./versions.env
tag=specplan-runner:smoke
secret=Sm0ke-Planted-Secret-4471

# The build checks every tool download against its SHA-256 pin from versions.env
# (and the release's checksum file), and every provider package against
# providers.lock.hcl.
docker build -q -f images/runner/Dockerfile -t "$tag" \
  --build-arg GO_IMAGE="$RUNNER_GO_IMAGE" \
  --build-arg BASE_IMAGE="$RUNNER_BASE_IMAGE" \
  --build-arg OPENTOFU_VERSION="$OPENTOFU_VERSION" \
  --build-arg TERRAGRUNT_VERSION="$TERRAGRUNT_VERSION" \
  --build-arg CONFTEST_VERSION="$CONFTEST_VERSION" \
  --build-arg GITLEAKS_VERSION="$GITLEAKS_VERSION" \
  --build-arg OPENTOFU_SHA256_LINUX_AMD64="$OPENTOFU_SHA256_LINUX_AMD64" \
  --build-arg TERRAGRUNT_SHA256_LINUX_AMD64="$TERRAGRUNT_SHA256_LINUX_AMD64" \
  --build-arg CONFTEST_SHA256_LINUX_AMD64="$CONFTEST_SHA256_LINUX_AMD64" \
  --build-arg GITLEAKS_SHA256_LINUX_AMD64="$GITLEAKS_SHA256_LINUX_AMD64" \
  --build-arg OPENTOFU_SHA256_LINUX_ARM64="$OPENTOFU_SHA256_LINUX_ARM64" \
  --build-arg TERRAGRUNT_SHA256_LINUX_ARM64="$TERRAGRUNT_SHA256_LINUX_ARM64" \
  --build-arg CONFTEST_SHA256_LINUX_ARM64="$CONFTEST_SHA256_LINUX_ARM64" \
  --build-arg GITLEAKS_SHA256_LINUX_ARM64="$GITLEAKS_SHA256_LINUX_ARM64" \
  --build-arg TERRAGRUNT_LICENSE_SHA256="$TERRAGRUNT_LICENSE_SHA256" . >/dev/null

# The Plan API image, as `make image-planapi` builds it, for its licence check.
api_tag=specplan-planapi:smoke
docker build -q --platform linux/amd64 -f images/planapi/Dockerfile -t "$api_tag" \
  --build-arg GO_IMAGE="$RUNNER_GO_IMAGE" \
  --build-arg PLANAPI_BASE_IMAGE="$PLANAPI_BASE_IMAGE" . >/dev/null

work=$(mktemp -d)
containers=""
trap 'for c in $containers; do docker rm -f "$c" >/dev/null 2>&1 || true; done; rm -rf "$work"' EXIT

# Licence texts (NOTICE). Each image's /usr/share/licenses/specplan is copied
# out with docker cp, which needs no shell in the image (the Plan API's has
# none), and checked here: the repository's LICENSE and NOTICE, the Go standard
# library's licence, and a non-empty licence file for every module the binary
# itself records as linked (`go version -m`, run in the Go image with no
# network), so a module missing from the image's list fails too.
fail=0
check_licenses() { # <image> <binary path in the image> <name> [docker create flags]
  # shellcheck disable=SC2086 # the flags are split on purpose
  c=$(docker create ${4:-} "$1")
  containers="$containers $c"
  mkdir -p "$work/$3"
  docker cp -q "$c:/usr/share/licenses/specplan" "$work/$3/licenses"
  docker cp -q "$c:$2" "$work/$3/binary"
  for f in LICENSE NOTICE; do
    cmp -s "$f" "$work/$3/licenses/$f" || { echo "FAIL: $3 image: /usr/share/licenses/specplan/$f is missing or differs from the repository's" >&2; fail=1; }
  done
  [ -s "$work/$3/licenses/go/LICENSE" ] || { echo "FAIL: $3 image: the Go standard library's licence is missing" >&2; fail=1; }
  chmod -R a+rX "$work/$3"
  docker run --rm --network none -v "$work/$3:/x:ro" "$RUNNER_GO_IMAGE" go version -m /x/binary \
    | awk '$1 == "dep" { print $2, $3 }' | sort -u > "$work/$3/deps.txt"
  [ -s "$work/$3/deps.txt" ] || { echo "FAIL: $3 image: go version -m lists no modules for the binary" >&2; fail=1; }
  while read -r path version; do
    grep -qxF "$path $version" "$work/$3/licenses/go-modules.txt" ||
      { echo "FAIL: $3 image: module $path $version is linked but not in go-modules.txt" >&2; fail=1; }
    found=0
    for f in "$work/$3/licenses/go-modules/$path@$version"/*; do
      if [ -s "$f" ]; then found=1; fi
    done
    [ "$found" -eq 1 ] || { echo "FAIL: $3 image: no licence file for module $path $version" >&2; fail=1; }
  done < "$work/$3/deps.txt"
  echo "$3 image: LICENSE, NOTICE, the Go standard library's licence, and $(wc -l < "$work/$3/deps.txt" | tr -d ' ') module licences"
}
check_licenses "$api_tag" /planapi planapi "--platform linux/amd64"
check_licenses "$tag" /usr/local/bin/runner runner
# The runner image's tools: OpenTofu, Terragrunt, conftest, and gitleaks from
# their releases (Terragrunt's from its repository at the pinned tag), and git
# from Debian.
c=$(docker create "$tag")
containers="$containers $c"
docker cp -q "$c:/usr/share/doc/git/copyright" "$work/runner/git-copyright"
for f in tools/opentofu/LICENSE tools/terragrunt/LICENSE.txt tools/conftest/LICENSE tools/gitleaks/LICENSE; do
  [ -s "$work/runner/licenses/$f" ] || { echo "FAIL: runner image: /usr/share/licenses/specplan/$f is missing" >&2; fail=1; }
done
[ -s "$work/runner/git-copyright" ] || { echo "FAIL: runner image: git's licence (/usr/share/doc/git/copyright) is missing" >&2; fail=1; }
grep -q "Mozilla Public License" "$work/runner/licenses/tools/opentofu/LICENSE" || { echo "FAIL: runner image: OpenTofu's LICENSE is not the MPL" >&2; fail=1; }
[ "$fail" -eq 0 ] || exit 1
echo "runner image: OpenTofu, Terragrunt, conftest, gitleaks, and git licences"
cp images/runner/smoke/request.json images/runner/smoke/secrets.json "$work/"
COPYFILE_DISABLE=1 tar --zstd -cf "$work/bundle.tar.zst" -C images/runner/smoke/bundle .
chmod -R a+rX "$work"

docker run --rm --network none --read-only --tmpfs /tmp:rw,exec \
  -v "$work:/smoke:ro" \
  -e SPECPLAN_HOST=memory \
  -e SPECPLAN_WORKSPACE=smoke-ws \
  -e SPECPLAN_RUN_ID=smoke-run-0001 \
  -e SPECPLAN_LOCAL_RUN_DIR=/smoke \
  -e 'SPECPLAN_STATE_LOCATIONS=[{"cloud":"gcp","backend":"gcs","bucket":"example-state","prefix":"smoke/","workspace":"smoke-ws"}]' \
  -e 'SPECPLAN_THIRD_PARTY_CREDENTIALS={"TF_VAR_api_token":"api-token"}' \
  -e 'SPECPLAN_CATALOG={"providers":["registry.opentofu.org/hashicorp/random"]}' \
  -e TF_CLI_ARGS_plan=-lock=true \
  "$tag" > "$work/chunks.jsonl" 2> "$work/log.jsonl" || { cat "$work/log.jsonl" >&2; exit 1; }

cat "$work/chunks.jsonl"
fail=0
for form in "$secret" "$(printf %s "$secret" | base64)"; do
  if grep -qF -- "$form" "$work/chunks.jsonl"; then
    echo "FAIL: a chunk contains the planted secret ($form)" >&2
    fail=1
  fi
done
tail -n 1 "$work/chunks.jsonl" | grep -q '"kind":"status"' || { echo "FAIL: the last chunk is not the status" >&2; fail=1; }
tail -n 1 "$work/chunks.jsonl" | grep -q 'succeeded' || { echo "FAIL: the run did not succeed" >&2; cat "$work/log.jsonl" >&2; fail=1; }
grep -q 'random_password.db will be created' "$work/chunks.jsonl" || { echo "FAIL: no plan text for the mirrored provider" >&2; fail=1; }
# conftest ran, as the tool user, on the image's policy: a policy chunk with a
# result, not one that says the policy was skipped.
grep '"kind":"policy"' "$work/chunks.jsonl" | grep -q 'result' || { echo "FAIL: no policy chunk: the plan policy was not evaluated" >&2; fail=1; }
if grep '"kind":"policy"' "$work/chunks.jsonl" | grep -q 'skipped'; then echo "FAIL: the plan policy was skipped" >&2; fail=1; fi
[ "$fail" -eq 0 ] && echo "smoke test passed"
exit "$fail"

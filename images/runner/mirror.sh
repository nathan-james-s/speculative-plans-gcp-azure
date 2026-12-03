#!/bin/sh
# Builds a provider filesystem mirror (the layout `tofu providers mirror` writes)
# from providers.hcl, and checks every package against the SHA-256 recorded for it
# in providers.lock.hcl. A package whose hash is not there fails the build, so a
# provider release replaced after it was pinned is never mirrored.
#
#   sh images/runner/mirror.sh <out-dir> [provider ...]
#
# With no provider named, every provider in providers.hcl is mirrored (the runner
# image); otherwise only those named (the tests' mirror, `make provider-mirror`).
# TOFU is the OpenTofu binary (default: tofu on PATH) and PLATFORM the target
# platform, such as linux_amd64 (default: OpenTofu's own). When every package is
# already in <out-dir> and matches its pin, nothing is downloaded.
#
# PROVIDERS names another providers file in place of providers.hcl, pinned in the
# file of the same name ending in .lock.hcl: `make provider-mirror` adds the
# test-only providers of test-providers.hcl to the tests' mirror this way.
#
# To change a provider, change its version in providers.hcl, then refresh the pins
# from the repository root, review the diff, and commit both files:
#
#   cp images/runner/providers.hcl <empty dir>/providers.tf
#   tofu -chdir=<empty dir> providers lock -platform=linux_amd64 -platform=linux_arm64
#   cp <empty dir>/.terraform.lock.hcl images/runner/providers.lock.hcl
set -eu

out=${1:?usage: mirror.sh <out-dir> [provider ...]}
shift
here=$(cd "$(dirname "$0")" && pwd)
providers=${PROVIDERS:-$here/providers.hcl}
case "$providers" in
*.hcl) lock=${providers%.hcl}.lock.hcl ;;
*) echo "mirror.sh: PROVIDERS must name a .hcl file" >&2; exit 1 ;;
esac
[ -f "$providers" ] && [ -f "$lock" ] || { echo "mirror.sh: $providers or $lock is missing" >&2; exit 1; }
pins=${lock##*/}
tofu=${TOFU:-tofu}
platform=${PLATFORM:-$("$tofu" version -json | sed -n 's/.*"platform": *"\([^"]*\)".*/\1/p')}
case "$platform" in
*_*) ;;
*) echo "mirror.sh: no platform (set PLATFORM, for example linux_amd64)" >&2; exit 1 ;;
esac

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT INT TERM

# name source version, one line per provider of the providers file.
awk '
$2 == "=" && $3 == "{" { name = $1; src = ""; next }
name != "" && $1 == "source" { src = $3; gsub(/"/, "", src); next }
name != "" && $1 == "version" { ver = $3; gsub(/"/, "", ver); print name, src, ver; name = "" }
' "$providers" >"$work/all"
[ -s "$work/all" ] || { echo "mirror.sh: no provider found in $providers" >&2; exit 1; }

if [ "$#" -gt 0 ]; then
	: >"$work/list"
	for want in "$@"; do
		awk -v w="$want" '$1 == w' "$work/all" >"$work/one"
		[ -s "$work/one" ] || { echo "mirror.sh: $want is not in ${providers##*/}" >&2; exit 1; }
		cat "$work/one" >>"$work/list"
	done
else
	cp "$work/all" "$work/list"
fi

sha256() {
	if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d' ' -f1
}

# verify [quiet]: every listed provider's package for the platform is in the
# mirror, its version is the one pinned, and its SHA-256 is one of its pins.
verify() {
	while read -r name src ver; do
		zip="$out/registry.opentofu.org/$src/terraform-provider-${src##*/}_${ver}_${platform}.zip"
		if [ ! -f "$zip" ]; then
			[ -n "${1:-}" ] || echo "mirror.sh: $src $ver for $platform was not mirrored" >&2
			return 1
		fi
		block=$(awk -v p="provider \"registry.opentofu.org/$src\" {" '$0 == p { on = 1; next } on && /^}/ { exit } on' "$lock")
		if ! printf '%s\n' "$block" | grep -q "^  version *= \"$ver\"$"; then
			echo "mirror.sh: $pins does not pin $src $ver; refresh it (see the top of this script)" >&2
			exit 1
		fi
		sum=$(sha256 "$zip")
		if ! printf '%s\n' "$block" | grep -q "\"zh:$sum\""; then
			echo "mirror.sh: $zip has SHA-256 $sum, which $pins does not pin for $src $ver" >&2
			exit 1
		fi
	done <"$work/list"
}

mkdir -p "$out"
out=$(cd "$out" && pwd)
if verify quiet; then
	echo "mirror.sh: $(wc -l <"$work/list" | tr -d ' ') provider(s) for $platform in $out, each matching its pin"
	exit 0
fi

{
	echo 'terraform {'
	echo '  required_providers {'
	while read -r name src ver; do
		printf '    %s = {\n      source  = "%s"\n      version = "%s"\n    }\n' "$name" "$src" "$ver"
	done <"$work/list"
	echo '  }'
	echo '}'
} >"$work/providers.tf"
cp "$lock" "$work/.terraform.lock.hcl"
(cd "$work" && "$tofu" providers mirror -platform="$platform" "$out")
verify
echo "mirror.sh: mirrored $(wc -l <"$work/list" | tr -d ' ') provider(s) for $platform into $out, each matching its pin"

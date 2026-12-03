#!/bin/sh
# Compares the OpenTofu and Terragrunt versions pinned in versions.env with the
# stable releases published upstream, and rewrites the pins.
#
#   sh .github/scripts/bump-tools.sh [--check] [--latest] [tofu] [terragrunt]
#
# With no tool named, both are handled. By default a tool moves to the newest
# patch release of the minor version it is pinned at; --latest moves it to the
# newest stable release of all, which can be a new minor or major version.
#
# Without --check, each tool that is behind gets its version line and every line
# derived from it rewritten in versions.env: the SHA-256 of the linux/amd64 and
# linux/arm64 downloads, copied from the checksum file published with the
# release, and for Terragrunt the SHA-256 of LICENSE.txt at the release's tag.
# Nothing else is changed: review the diff, run the tests, and open a pull
# request. The checksums are taken on trust from the release at the time of the
# bump; from then on every install and image build must match them.
#
# With --check nothing is written. The pins and the releases are printed (as a
# table in the job summary under GitHub Actions) and the exit status is 1 when a
# tool is behind the release this run would move it to.
#
# Stable releases are the tags named v<major>.<minor>.<patch> with nothing after
# them; release candidates, alphas, and betas carry a suffix and are ignored.
# Needs git, curl, awk, and sha256sum or shasum. Works on Linux and macOS.
set -eu

check=0
latest=0
tools=
for arg in "$@"; do
	case "$arg" in
	--check) check=1 ;;
	--latest) latest=1 ;;
	tofu | terragrunt) tools="$tools $arg" ;;
	*)
		echo "usage: bump-tools.sh [--check] [--latest] [tofu] [terragrunt]" >&2
		exit 2
		;;
	esac
done
[ -n "$tools" ] || tools="tofu terragrunt"

root=$(cd "$(dirname "$0")/../.." && pwd)
env_file="$root/versions.env"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT INT TERM

github=https://github.com
raw=https://raw.githubusercontent.com
fetch() { curl -fsSL --retry 3 -o "$2" "$1"; }
sha256() {
	if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d' ' -f1
}

# pinned <KEY>: the value of KEY in versions.env.
pinned() {
	awk -F= -v k="$1" '$1 == k { sub(/^[^=]*=/, ""); print; n++ } END { if (n != 1) exit 1 }' "$env_file" ||
		{ echo "versions.env: $1 is not set exactly once" >&2; exit 1; }
}

# stable_versions <owner/repository>: every stable release, oldest first.
stable_versions() {
	git ls-remote --tags --refs "$github/$1" |
		sed -n 's|^.*refs/tags/v\([0-9][0-9]*\.[0-9][0-9]*\.[0-9][0-9]*\)$|\1|p' |
		sort -t. -k1,1n -k2,2n -k3,3n
}

# listed <file name> <checksum file>: the SHA-256 the checksum file gives the
# file, which must be listed exactly once.
listed() {
	sum=$(awk -v f="$1" '{ n = $2; sub(/^\*/, "", n); if (n == f) print $1 }' "$2")
	if [ "$(printf '%s\n' "$sum" | grep -c .)" -ne 1 ] || ! printf '%s' "$sum" | grep -Eq '^[0-9a-f]{64}$'; then
		echo "$1: not listed exactly once with a SHA-256 in the release's checksum file" >&2
		exit 1
	fi
	printf '%s\n' "$sum"
}

# set_pin <KEY> <value>: replaces KEY's line in versions.env, which must exist.
set_pin() {
	awk -F= -v k="$1" -v v="$2" '$1 == k { print k "=" v; n++; next } { print } END { if (n != 1) exit 1 }' \
		"$env_file" >"$work/versions.env" ||
		{ echo "versions.env: $1 is not set exactly once" >&2; exit 1; }
	cat "$work/versions.env" >"$env_file"
}

summary() {
	[ -z "${GITHUB_STEP_SUMMARY:-}" ] || printf '%s\n' "$1" >>"$GITHUB_STEP_SUMMARY"
}

behind=0
summary "| tool | pinned | newest patch | newest stable |"
summary "| --- | --- | --- | --- |"

for tool in $tools; do
	case "$tool" in
	tofu) name=OpenTofu key=OPENTOFU repo=opentofu/opentofu ;;
	terragrunt) name=Terragrunt key=TERRAGRUNT repo=gruntwork-io/terragrunt ;;
	esac
	current=$(pinned "${key}_VERSION")
	printf '%s' "$current" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$' ||
		{ echo "versions.env: ${key}_VERSION $current is not <major>.<minor>.<patch>" >&2; exit 1; }
	line=${current%.*}

	stable_versions "$repo" >"$work/$tool.versions"
	newest=$(tail -n 1 "$work/$tool.versions")
	newest_patch=$(awk -v p="$line." 'index($0, p) == 1' "$work/$tool.versions" | tail -n 1)
	if [ -z "$newest" ] || [ -z "$newest_patch" ]; then
		echo "$name: no stable release found for $line.x at $github/$repo" >&2
		exit 1
	fi
	# The pin must be a published release, and never ahead of the newest one.
	grep -qxF "$current" "$work/$tool.versions" ||
		{ echo "$name: the pinned $current is not a stable release at $github/$repo" >&2; exit 1; }

	target=$newest_patch
	[ "$latest" -eq 0 ] || target=$newest
	echo "$name: pinned $current, newest patch $newest_patch, newest stable $newest"
	summary "| $name | $current | $newest_patch | $newest |"
	if [ "$newest" != "$newest_patch" ] && [ "$latest" -eq 0 ]; then
		note="$name $newest is a newer minor or major version than the pinned $line.x; move to it with --latest when you are ready to test it"
		echo "  $note"
		[ -z "${GITHUB_ACTIONS:-}" ] || echo "::warning::$note"
	fi
	[ "$target" != "$current" ] || continue

	behind=1
	if [ "$check" -eq 1 ]; then
		[ -z "${GITHUB_ACTIONS:-}" ] || echo "::error::$name is pinned at $current; $target is published"
		continue
	fi

	url="$github/$repo/releases/download/v$target"
	case "$tool" in
	tofu)
		fetch "$url/tofu_${target}_SHA256SUMS" "$work/sums"
		amd64=$(listed "tofu_${target}_linux_amd64.zip" "$work/sums")
		arm64=$(listed "tofu_${target}_linux_arm64.zip" "$work/sums")
		;;
	terragrunt)
		fetch "$url/SHA256SUMS" "$work/sums"
		amd64=$(listed terragrunt_linux_amd64 "$work/sums")
		arm64=$(listed terragrunt_linux_arm64 "$work/sums")
		fetch "$raw/$repo/v$target/LICENSE.txt" "$work/LICENSE.txt"
		set_pin TERRAGRUNT_LICENSE_SHA256 "$(sha256 "$work/LICENSE.txt")"
		;;
	esac
	set_pin "${key}_VERSION" "$target"
	set_pin "${key}_SHA256_LINUX_AMD64" "$amd64"
	set_pin "${key}_SHA256_LINUX_ARM64" "$arm64"
	echo "  versions.env: $name $current -> $target"
done

if [ "$check" -eq 1 ] && [ "$behind" -eq 1 ]; then
	summary ""
	summary "A pinned tool is behind. Run \`make bump-tools\`, run the tests, and open a pull request."
	echo "A pinned tool is behind: run make bump-tools, run the tests, and open a pull request." >&2
	exit 1
fi
[ "$behind" -eq 1 ] || echo "Nothing to change."

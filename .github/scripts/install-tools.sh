#!/bin/sh
# Installs the tools the tests run for real (OpenTofu, Terragrunt, conftest,
# gitleaks) into a directory, for CI on linux/amd64.
#
#   sh .github/scripts/install-tools.sh <dir> [tofu] [terragrunt] [conftest] [gitleaks]
#
# With no tool named, all four are installed. Versions and the expected SHA-256 of
# each linux/amd64 download come from versions.env, so a version is changed in one
# place; when you change one, change its *_SHA256_LINUX_AMD64 line with it, from the
# checksum file published with that release. Each download must match both the
# value in versions.env and the checksum file published with the release, so a
# release asset replaced after the fact fails the install. Under GitHub Actions the
# directory is added to PATH for the later steps.
set -eu

dir=${1:?usage: install-tools.sh <dir> [tool...]}
shift
[ "$#" -gt 0 ] || set -- tofu terragrunt conftest gitleaks

root=$(cd "$(dirname "$0")/../.." && pwd)
set -a
# shellcheck source=/dev/null
. "$root/versions.env"
set +a

case "$(uname -s)/$(uname -m)" in
	Linux/x86_64) ;;
	*) echo "install-tools.sh installs linux/amd64 tools for CI; this is $(uname -s)/$(uname -m)" >&2; exit 1 ;;
esac

mkdir -p "$dir"
dir=$(cd "$dir" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT INT TERM
cd "$work"

releases=https://github.com
fetch() { curl -fsSL --retry 3 -o "$2" "$1"; }

# verify <file> <published checksum file> <expected sha256 from versions.env>
verify() {
	: "${3:?no SHA-256 for $1 in versions.env}"
	published=$(awk -v f="$1" '{ n = $2; sub(/^\*/, "", n); if (n == f) print $1 }' "$2")
	if [ "$(printf '%s\n' "$published" | grep -c .)" -ne 1 ]; then
		echo "$1: not listed exactly once in the release's checksum file" >&2
		exit 1
	fi
	if [ "$published" != "$3" ]; then
		echo "$1: the release's checksum file says $published, versions.env says $3" >&2
		exit 1
	fi
	printf '%s  %s\n' "$3" "$1" | sha256sum -c -
}

for tool in "$@"; do
	case "$tool" in
	tofu)
		f="tofu_${OPENTOFU_VERSION}_linux_amd64.zip"
		url="$releases/opentofu/opentofu/releases/download/v${OPENTOFU_VERSION}"
		fetch "$url/$f" "$f"
		fetch "$url/tofu_${OPENTOFU_VERSION}_SHA256SUMS" tofu.sums
		verify "$f" tofu.sums "${OPENTOFU_SHA256_LINUX_AMD64:-}"
		unzip -q -o "$f" tofu -d "$dir"
		;;
	terragrunt)
		f=terragrunt_linux_amd64
		url="$releases/gruntwork-io/terragrunt/releases/download/v${TERRAGRUNT_VERSION}"
		fetch "$url/$f" "$f"
		fetch "$url/SHA256SUMS" terragrunt.sums
		verify "$f" terragrunt.sums "${TERRAGRUNT_SHA256_LINUX_AMD64:-}"
		install -m 0755 "$f" "$dir/terragrunt"
		;;
	conftest)
		f="conftest_${CONFTEST_VERSION}_Linux_x86_64.tar.gz"
		url="$releases/open-policy-agent/conftest/releases/download/v${CONFTEST_VERSION}"
		fetch "$url/$f" "$f"
		fetch "$url/checksums.txt" conftest.sums
		verify "$f" conftest.sums "${CONFTEST_SHA256_LINUX_AMD64:-}"
		tar --no-same-owner -xzf "$f" -C "$dir" conftest
		;;
	gitleaks)
		f="gitleaks_${GITLEAKS_VERSION}_linux_x64.tar.gz"
		url="$releases/gitleaks/gitleaks/releases/download/v${GITLEAKS_VERSION}"
		fetch "$url/$f" "$f"
		fetch "$url/gitleaks_${GITLEAKS_VERSION}_checksums.txt" gitleaks.sums
		verify "$f" gitleaks.sums "${GITLEAKS_SHA256_LINUX_AMD64:-}"
		tar --no-same-owner -xzf "$f" -C "$dir" gitleaks
		;;
	*)
		echo "unknown tool: $tool" >&2
		exit 1
		;;
	esac
done

for tool in "$@"; do
	chmod 0755 "$dir/$tool"
	case "$tool" in
	tofu) "$dir/tofu" version ;;
	terragrunt) "$dir/terragrunt" --version ;;
	conftest) "$dir/conftest" --version ;;
	gitleaks) "$dir/gitleaks" version ;;
	esac
done

if [ -n "${GITHUB_PATH:-}" ]; then
	echo "$dir" >>"$GITHUB_PATH"
fi

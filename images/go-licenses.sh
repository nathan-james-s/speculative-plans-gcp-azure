#!/bin/sh
# Collects the licence texts of a Go binary for its image: the Go standard
# library's LICENSE, and every LICENSE*, COPYING*, and NOTICE* file (any case)
# at the root of each module linked into the binary, from the module cache.
# Run in an image's build stage, after `go mod download`, with the same GOOS,
# GOARCH, and build tags as the binary's build, so the module list is the
# binary's own.
#
#   sh images/go-licenses.sh <main package> <output directory> [build tags]
#
# Writes <out>/go/LICENSE, <out>/go-modules/<module path>@<version>/<files>, and
# <out>/go-modules.txt (one "<module path> <version>" line per module, as the
# binary's own `go version -m` "dep" lines name them; the files of a replaced
# module are the replacement's). Fails if any module or the standard library
# has no licence file, so an image never ships without one.
set -eu

[ "$#" -ge 2 ] || { echo "usage: go-licenses.sh <main package> <output directory> [build tags]" >&2; exit 2; }
pkg=$1
out=$2
tags=${3:-}

# Every module (other than the main one) that provides a package linked into
# pkg, with the directory its files are in (the replacement's, if replaced).
mods=$(go list -deps -tags "$tags" -f '{{with .Module}}{{if not .Main}}{{.Path}} {{if .Version}}{{.Version}}{{else}}(devel){{end}} {{.Dir}}{{end}}{{end}}' "$pkg" | sort -u)
[ -n "$mods" ] || { echo "go-licenses: go list found no modules for $pkg" >&2; exit 1; }

mkdir -p "$out/go" "$out/go-modules"
: > "$out/go-modules.txt"
while read -r path version dir; do
  [ -n "$dir" ] && [ -d "$dir" ] || { echo "go-licenses: module $path $version is not in the module cache" >&2; exit 1; }
  dest="$out/go-modules/$path@$version"
  mkdir -p "$dest"
  n=0
  for f in "$dir"/*; do
    [ -f "$f" ] && [ -s "$f" ] || continue
    case $(basename "$f" | tr '[:upper:]' '[:lower:]') in
      licen[cs]e*|copying*|notice*)
        cp "$f" "$dest/"
        n=$((n + 1))
        ;;
    esac
  done
  [ "$n" -gt 0 ] || { echo "go-licenses: module $path $version has no LICENSE, COPYING, or NOTICE file in $dir" >&2; exit 1; }
  printf '%s %s\n' "$path" "$version" >> "$out/go-modules.txt"
done <<MODULES
$mods
MODULES

goroot=$(go env GOROOT)
[ -s "$goroot/LICENSE" ] || { echo "go-licenses: the Go standard library's LICENSE is missing from $goroot" >&2; exit 1; }
cp "$goroot/LICENSE" "$out/go/LICENSE"
# Go's additional patent grant, where the distribution ships it.
if [ -s "$goroot/PATENTS" ]; then cp "$goroot/PATENTS" "$out/go/PATENTS"; fi

echo "go-licenses: $(wc -l < "$out/go-modules.txt" | tr -d ' ') modules and the standard library for $pkg"

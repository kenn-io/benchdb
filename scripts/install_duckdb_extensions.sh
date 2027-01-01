#!/usr/bin/env bash
set -euo pipefail

# Each signed extension must match both the embedded DuckDB version and the
# target platform. BenchDB loads these files with runtime downloads disabled:
# postgres_scanner for every archive, and httpfs and aws for S3 and GCS archives.
extensions=(postgres_scanner httpfs aws)
destination="${1:?usage: install_duckdb_extensions.sh DIRECTORY}"
case "$(uname -s)/$(uname -m)" in
  Linux/x86_64) platform=linux_amd64 library=linux-amd64 ;;
  Linux/aarch64 | Linux/arm64) platform=linux_arm64 library=linux-arm64 ;;
  Darwin/x86_64) platform=osx_amd64 library=darwin-amd64 ;;
  Darwin/arm64) platform=osx_arm64 library=darwin-arm64 ;;
  *) echo "DuckDB extension packaging requires Linux or macOS on amd64 or arm64" >&2; exit 1 ;;
esac

# The Go module that holds the DuckDB library names the release it was built from.
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
module="go.duckdb.org/libduckdb/$library"
go -C "$root" mod download "$module"
provenance="$(go -C "$root" list -m -f '{{.Dir}}' "$module")/provenance.json"
version="$(sed -nE 's/.*"duckdb_version": *"(v[0-9]+\.[0-9]+\.[0-9]+)".*/\1/p' "$provenance")"
if [[ -z "$version" ]]; then
  echo "no DuckDB release in $provenance" >&2
  exit 1
fi

directory="$destination/$version/$platform"
mkdir -p "$directory"
download=""
trap 'rm -f "$download"' EXIT
for name in "${extensions[@]}"; do
  extension="$directory/$name.duckdb_extension"
  if [[ -s "$extension" ]]; then
    continue
  fi
  download="$(mktemp "$directory/.$name.XXXXXX")"
  curl --fail --silent --show-error --location --retry 3 \
    "https://extensions.duckdb.org/$version/$platform/$name.duckdb_extension.gz" \
    | gzip -d > "$download"
  chmod 0644 "$download"
  mv "$download" "$extension"
  download=""
done

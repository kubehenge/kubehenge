#!/bin/sh
# Writes a release's MCP Registry entry to standard output:
#
#   scripts/registry-entry.sh <version> <the release's SHA256SUMS>
set -eu

version=${1:?usage: $0 <version> <SHA256SUMS>}
sums=${2:?usage: $0 <version> <SHA256SUMS>}
bundle=kubehenge-cli_${version}_all.mcpb
hash=$(awk -v file="${bundle}" '$2 == file { print $1 }' "${sums}")
[ -n "${hash}" ] || {
    echo "registry-entry: ${sums} has no checksum of ${bundle}" >&2
    exit 1
}
sed -e "s/0\.0\.0/${version}/g" -e "s/0\{64\}/${hash}/" "$(dirname "$0")/../appliance/mcpb/server.json"

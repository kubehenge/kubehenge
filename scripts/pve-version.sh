#!/bin/sh
set -eu

here=$(cd "$(dirname "$0")" && pwd)
index=https://download.proxmox.com/debian/pve/dists/trixie/pve-no-subscription/binary-amd64/Packages.gz

work=$(mktemp -d)
trap 'rm -rf "${work}"' EXIT

"${here}/fetch.sh" "${index}" "${work}/Packages.gz" || {
    echo "pve-version: could not read ${index}" >&2
    exit 1
}
gzip -dc "${work}/Packages.gz" > "${work}/Packages" || {
    echo "pve-version: ${index} is not a gzip file" >&2
    exit 1
}
# sort -V orders versions as Debian does, a pre-release (9.0.0~10) before its release.
version=$(awk 'BEGIN { RS = ""; FS = "\n" }
    {
        name = ""; version = ""
        for (i = 1; i <= NF; i++) {
            if ($i ~ /^Package: /) name = substr($i, 10)
            if ($i ~ /^Version: /) version = substr($i, 10)
        }
        if (name == "pve-manager" && version != "") print version
    }' "${work}/Packages" | sort -V | tail -n 1)
if [ -z "${version}" ]; then
    echo "pve-version: ${index} lists no pve-manager" >&2
    exit 1
fi
echo "version=${version}"
if [ -n "${1:-}" ]; then
    echo "prefix=e2e-pve-${1}-${version}-"
fi

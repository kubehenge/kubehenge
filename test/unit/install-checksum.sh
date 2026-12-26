#!/bin/sh
# Unit test of how appliance/install.sh takes a local release archive's SHA-256 from the checksum
# file beside it. It runs the script's own function, so it needs no Proxmox VE.
#
#   test/unit/install-checksum.sh
set -eu

here=$(dirname "$0")
script=${here}/../../appliance/install.sh
work=$(mktemp -d)
trap 'rm -rf "${work}"' EXIT

sed -n '/^release_checksum() {/,/^}/p' "${script}" > "${work}/functions.sh"
# shellcheck disable=SC1091 # written above
. "${work}/functions.sh"

archive=${work}/kubehenge_1.2.3_linux_amd64.tar.gz
failures=0
# check <what> <expected>
check() {
    got=$(release_checksum "${archive}")
    if [ "${got}" != "$2" ]; then
        printf 'FAIL: %s: expected [%s], got [%s]\n' "$1" "$2" "${got}"
        failures=$((failures + 1))
    fi
}

check 'no checksum file' ''
printf '%s\n' 'aaaa  install.sh' 'bbbb  kubehenge_1.2.3_linux_amd64.tar.gz' > "${work}/kubehenge_1.2.3_SHA256SUMS"
check 'the archive beside its checksum file' 'bbbb'
[ "${failures}" -eq 0 ] || exit 1
echo 'install-checksum: passed'

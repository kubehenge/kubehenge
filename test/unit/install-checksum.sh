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
sums=${work}/kubehenge_1.2.3_SHA256SUMS
fail() {
    echo "$*" >&2
    exit 1
}
export KUBEHENGE_VERSION=9.9.9 KUBEHENGE_SHA256=cccc
failures=0
# check <what> <expected>
check() {
    got=$(release_checksum "${archive}" 2>&1) || :
    if [ "${got}" != "$2" ]; then
        printf 'FAIL: %s: expected [%s], got [%s]\n' "$1" "$2" "${got}"
        failures=$((failures + 1))
    fi
}

check 'no checksum file' "--release needs --sha256, or the release's _SHA256SUMS file beside it"
printf '%s\n' 'aaaa  install.sh' 'bbbb  kubehenge_1.2.3_linux_amd64.tar.gz' > "${sums}"
check 'the archive beside its checksum file' 'bbbb'
printf '%s\r\n' 'bbbb  kubehenge_1.2.3_linux_amd64.tar.gz' > "${sums}"
check 'Windows line ends' 'bbbb'
printf '%s\n' 'bbbb *kubehenge_1.2.3_linux_amd64.tar.gz' > "${sums}"
check 'the binary form' 'bbbb'
printf '%s\n' 'aaaa  install.sh' > "${sums}"
check 'an archive the file does not list' 'kubehenge_1.2.3_SHA256SUMS lists no kubehenge_1.2.3_linux_amd64.tar.gz'
KUBEHENGE_VERSION=1.2.3
check "the script's own release" 'cccc'
[ "${failures}" -eq 0 ] || exit 1
echo 'install-checksum: passed'

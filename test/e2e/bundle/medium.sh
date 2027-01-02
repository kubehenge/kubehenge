#!/bin/sh
# shellcheck disable=SC2310 # the helpers end with could_not_run or report through proof, never through set -e
set -eu

# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"
bundle_init "${1:?usage: $0 <work directory>}"
# shellcheck source=/dev/null
. "${work}/env"
# shellcheck source=../ci/templates.sh
. "${repo}/test/e2e/ci/templates.sh"
kubernetes_versions "${repo}" || could_not_run "reading the Kubernetes versions"

table=kubehenge_proof_medium
cleanup() {
    sudo nft delete table ip "${table}" 2> /dev/null || true
    stop_servers
}
trap cleanup EXIT

export KUBEHENGE_PROOF_MEDIUM="${dir}/medium"
export KUBEHENGE_E2E_KUBERNETES_VERSION="${to}"
export KUBEHENGE_E2E_POOL=kubehenge-templates
mkdir -p "${KUBEHENGE_PROOF_MEDIUM}/site"

run() {
    if ! (cd "${repo}" && go test -tags e2e -run "^$1\$" -count=1 -v -timeout "$2" ./pkg/templates) \
        > "${dir}/$1.log" 2>&1; then
        cat "${dir}/$1.log"
        could_not_run "$1 did not end"
    fi
    cat "${dir}/$1.log"
    grep '^PROOF' "${dir}/$1.log" >> "${out}" || could_not_run "$1 proved nothing"
}

run TestProofMediumMake 60m

# Proxmox VE and its guests reach nothing outside; the test itself refuses outside hosts.
command -v nft > /dev/null || sudo apt-get install -y -qq nftables > /dev/null
sudo nft -f - << EOF || could_not_run "cutting Proxmox VE off"
add table ip ${table}
add chain ip ${table} forward { type filter hook forward priority -10; }
add rule ip ${table} forward ip saddr { 172.20.99.0/24, 172.21.99.2 } ip daddr != { 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16 } counter drop
EOF
if pve timeout 15 curl -s -o /dev/null https://repo.almalinux.org/; then
    could_not_run "Proxmox VE still reaches the internet"
fi
fileserver 172.21.99.1 8091 "${KUBEHENGE_PROOF_MEDIUM}/site" "${dir}/site.log"

run TestProofMediumBuild 100m

#!/bin/sh
# The log scan of a finished lane (test/e2e/log-scan.sh): every pod's logs and events in the clusters
# whose kubeconfigs the run left, the appliance's journal and the node journals the collection
# gathered. Prints the findings and writes the whole scan to <out>.
#
#   test/e2e/ci/scan.sh <lane> <e2e dir> <out dir>
#
# KUBEHENGE_E2E_LOG_SCAN is warn or fail (the workflow's switch, fail when unset).
set -eu

lane=${1:?the lane}
e2e=${2:?the e2e directory}
out=${3:?the output directory}
here=$(cd "$(dirname "$0")" && pwd)
work=${out}
export work
mkdir -p "${out}"
KUBEHENGE_E2E_SCAN_FILE=${out}/log-scan.txt
export KUBEHENGE_E2E_SCAN_FILE
# log-scan.sh finds the allow-list beside the script that sources it, which here is one level down.
KUBEHENGE_E2E_LOG_ALLOW=${KUBEHENGE_E2E_LOG_ALLOW:-${here}/../log-allow.txt}
export KUBEHENGE_E2E_LOG_ALLOW
fail() {
    printf 'FAIL: %s\n' "$*" >&2
    exit 1
}
# shellcheck source=../log-scan.sh
. "${here}/../log-scan.sh"

management() { kubectl --kubeconfig "${e2e}/kubeconfig.yaml" get --raw "$1"; }
workload() { kubectl --kubeconfig "${KUBEHENGE_E2E_WORKLOAD_KUBECONFIG:-}" get --raw "$1"; }
if [ -s "${e2e}/kubeconfig.yaml" ]; then
    scan_cluster management management
fi
if [ -s "${KUBEHENGE_E2E_WORKLOAD_KUBECONFIG:-/nonexistent}" ]; then
    scan_cluster workload workload
fi
# The appliance's journal and the node journals the collection holds.
if docker exec kubehenge-e2e-pve pct status 900 > /dev/null 2>&1; then
    docker exec kubehenge-e2e-pve pct exec 900 -- journalctl --no-pager -o short-iso > "${out}/appliance-journal.txt" 2> /dev/null || true
    scan_text appliance "${out}/appliance-journal.txt"
fi
for journal in "${out}"/guests/*/journal* "${e2e}"/guests/*/journal*; do
    [ -f "${journal}" ] || continue
    scan_text "node-$(basename "$(dirname "${journal}")")" "${journal}"
done
# What the lane itself scanned before its teardown, for the same artefact, before a finding below ends this.
cp "${e2e}"/scan-in-lane/* "${out}/" 2> /dev/null || true
# The allow-list names a lane by its script, without the lanes or variant CI adds to the name.
scan_report "${lane%%[,+]*}"
# The lanes inside the Proxmox VE container see no job summary, so their findings go there from here.
if [ "${KUBEHENGE_E2E_LOG_SCAN:-fail}" = warn ] && [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
    {
        printf '### Log scan findings of the lane itself (advisory, not failing this run)\n\n'
        grep -h '^FINDING: ' "${e2e}"/scan-in-lane/log-scan-*.txt 2> /dev/null | sed 's/^FINDING: /- /' || true
    } >> "${GITHUB_STEP_SUMMARY}"
fi

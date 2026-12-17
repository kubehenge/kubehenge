#!/bin/sh
set -eu

run=${1:?usage: $0 <run id>}
here=$(cd "$(dirname "$0")" && pwd)
base=$(mktemp -d)
trap 'rm -rf "${base}"' EXIT
work=${base}/work
export work
fail() {
    printf 'FAIL: %s\n' "$*" >&2
    exit 1
}
# shellcheck source=../log-scan.sh
. "${here}/../log-scan.sh"

gh run download "${run}" -R kubehenge/kubehenge -p 'e2e-log-scan-*' -D "${base}/in"
total=0
for grouped in "${base}"/in/*/*.grouped; do
    [ -f "${grouped}" ] || continue
    lane=$(sed -n '1s/^log scan of \(.*\): component, kind.*$/\1/p' "${grouped%.grouped}.txt")
    : "${lane:?no lane in ${grouped%.grouped}.txt}"
    scan_judge "${lane}" "${grouped}" "${here}/../log-allow.txt" "${base}/unallowed" > /dev/null
    if [ -s "${base}/unallowed" ]; then
        printf '%s (%s):\n' "${lane}" "${grouped#"${base}"/in/}"
        awk -F '\t' '{ printf "  %s: %s: %s (x%s, first %s)\n", $1, $2, $3, $4, $5 }' "${base}/unallowed"
        total=$((total + $(wc -l < "${base}/unallowed")))
    fi
done
printf '%s findings the current allow-list does not name\n' "${total}"
[ "${total}" -eq 0 ]

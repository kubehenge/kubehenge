#!/bin/sh
# Unit test of the log scan (test/e2e/log-scan.sh): a clean cluster passes, and a restart, a Warning
# event, an unready pod and a panic each fail it unless the allow-list names them.
#
#   test/unit/log-scan.sh
set -eu

here=$(dirname "$0")
base=$(mktemp -d)
trap 'rm -rf "${base}"' EXIT
fail() {
    printf 'FAIL: %s\n' "$*" >&2
    exit 1
}
# shellcheck source=../e2e/log-scan.sh
. "${here}/../e2e/log-scan.sh"

pods='{"items":[{"metadata":{"namespace":"ns","name":"app-abcde-fghij","ownerReferences":[{"kind":"ReplicaSet","name":"app-abcde"}]},
  "status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}],"containerStatuses":[{"name":"c","restartCount":0}]}}]}'
events='{"items":[]}'
nodes='{"items":[{"metadata":{"name":"n1"}}]}'
log='2026-01-01T00:00:00Z started'
getter() {
    case "$1" in
        /api/v1/pods) printf '%s' "${pods}" ;;
        /api/v1/events) printf '%s' "${events}" ;;
        /api/v1/nodes) printf '%s' "${nodes}" ;;
        *) printf '%s\n' "${log}" ;;
    esac
}
passes=0 failures=0
# run <what> <expected: pass|fail> [allow-list line]
run() {
    work=$(mktemp -d -p "${base}")
    allow=${work}/allow
    printf '%s\n' "${3:-# none}" > "${allow}"
    result=$( (
        KUBEHENGE_E2E_LOG_ALLOW=${allow} KUBEHENGE_E2E_LOG_SCAN=fail
        export KUBEHENGE_E2E_LOG_ALLOW KUBEHENGE_E2E_LOG_SCAN
        # shellcheck disable=SC2310 # the subshell's status is the result.
        scan_cluster m getter
        # shellcheck disable=SC2310
        scan_report lane.sh
    ) 2>&1) && got=pass || got=fail
    if [ "${got}" = "$2" ]; then
        passes=$((passes + 1))
    else
        printf 'FAIL: %s should %s, said: %s\n' "$1" "$2" "${result}"
        failures=$((failures + 1))
    fi
}
run "a clean cluster" pass
log='2026-01-01T00:00:00Z panic: boom'
run "a panic" fail
run "a panic the lane allows" pass 'lane.sh | m:* | log: panic: boom | on purpose'
run "a panic another lane allows" fail 'other.sh | m:* | log: panic: boom | on purpose'
log='ok'
events='{"items":[{"type":"Warning","reason":"BackOff","message":"x","count":3,"involvedObject":{"kind":"Pod","namespace":"ns","name":"app"}}]}'
run "a Warning event" fail
events='{"items":[]}'
pods=$(printf '%s' "${pods}" | jq '.items[0].status.containerStatuses[0].restartCount = 2')
run "a restart" fail
KUBEHENGE_E2E_RESTARTS=report
export KUBEHENGE_E2E_RESTARTS
run "a restart on a host that starves its guests" pass
scan_log=${log}
log='2026-01-01T00:00:00Z panic: boom'
run "a panic on a host that starves its guests" fail
log=${scan_log}
unset KUBEHENGE_E2E_RESTARTS
pods=$(printf '%s' "${pods}" | jq '.items[0].status.containerStatuses[0].restartCount = 0 | .items[0].status.conditions[0].status = "False"')
run "a pod not ready" fail
pods=$(printf '%s' "${pods}" | jq '.items[0].spec.nodeName = "n1"')
run "a pod not ready on a node" fail
pods=$(printf '%s' "${pods}" | jq '.items[0].spec.nodeName = "gone"')
run "a pod not ready on a node that is gone" pass
pods=$(printf '%s' "${pods}" | jq 'del(.items[0].spec)')
pods=$(printf '%s' "${pods}" | jq '.items[0].status.conditions[0].status = "True"')
log='2026-01-01T00:00:00Z {"level":"error","ts":1.5,"msg":"Reconciler error","reconcileID":"abc","error":"dial tcp: refused","stacktrace":"x"}'
run "an alternation in a pattern" pass 'lane.sh | m:* | log: .*(refused|reset) | on purpose'
run "the error of a controller line, past its fields" fail 'lane.sh | m:* | log: .*dial tcp: reset | on purpose'
run "the error of a controller line, named" pass 'lane.sh | m:* | log: .*dial tcp: refused | on purpose'
# A pod of a Job made a moment ago may be Pending, an old one may not.
log=ok
now=$(date -u +%Y-%m-%dT%H:%M:%SZ)
pods=$(printf '%s' "${pods}" | jq --arg t "${now}" '.items[0].metadata.ownerReferences = [{"kind":"Job","name":"j"}] | .items[0].metadata.creationTimestamp = $t | .items[0].status.phase = "Pending"')
run "a Job's pod pending just after its creation" pass
pods=$(printf '%s' "${pods}" | jq '.items[0].metadata.creationTimestamp = "2020-01-01T00:00:00Z"')
run "a Job's pod pending for long" fail
pods=$(printf '%s' "${pods}" | jq '.items[0].metadata.ownerReferences = [{"kind":"ReplicaSet","name":"app-abcde","controller":true}] | .items[0].status.phase = "Failed" | .items[0].status.reason = "Terminated" | .items[0].status.message = "Pod was terminated in response to imminent node shutdown."')
run "a replaced pod the kubelet ended for a node shutdown" pass
pods=$(printf '%s' "${pods}" | jq '.items[0].status.reason = "Error" | .items[0].status.message = "x"')
run "a pod failed for another reason" fail
run "its reason in the allow-list" pass 'lane.sh | m:* | notready: pod .* is Failed and not Ready: Error | on purpose'
# The mode: warn lists the findings and passes, and an unset switch fails.
log='2026-01-01T00:00:00Z panic: boom'
work=$(mktemp -d -p "${base}")
printf '# none\n' > "${work}/allow"
(
    KUBEHENGE_E2E_LOG_ALLOW=${work}/allow KUBEHENGE_E2E_LOG_SCAN=warn GITHUB_STEP_SUMMARY=${work}/summary
    export KUBEHENGE_E2E_LOG_ALLOW KUBEHENGE_E2E_LOG_SCAN GITHUB_STEP_SUMMARY
    # shellcheck disable=SC2310
    scan_cluster m getter
    # shellcheck disable=SC2310
    scan_report lane.sh
) > /dev/null 2>&1 || fail "warn mode failed the lane"
grep -q 'panic: boom' "${work}/summary" || fail "warn mode left the finding out of the job summary"
(
    KUBEHENGE_E2E_LOG_ALLOW=${work}/allow
    export KUBEHENGE_E2E_LOG_ALLOW
    unset KUBEHENGE_E2E_LOG_SCAN
    # shellcheck disable=SC2310
    scan_cluster m getter
    # shellcheck disable=SC2310
    scan_report lane.sh
) > /dev/null 2>&1 && fail "an unset switch passed a finding"
printf '%d passed, %d failed\n' "${passes}" "${failures}"
[ "${failures}" -eq 0 ]

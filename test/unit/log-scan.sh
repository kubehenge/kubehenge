#!/bin/sh
# Unit test of the log scan (test/e2e/log-scan.sh): harm fails it unless the allow-list names it, and
# any other line of an outside component is only reported (test/e2e/ci/reported.sh).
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
        *) [ -z "${log}" ] || printf '%s\n' "${log}" ;;
    esac
}
passes=0 failures=0
prefix=m
# run <what> <expected: pass|report|fail> [allow-list line]
run() {
    work=$(mktemp -d -p "${base}")
    allow=${work}/allow
    printf '%s\n' "${3:-# none}" > "${allow}"
    result=$( (
        KUBEHENGE_E2E_LOG_ALLOW=${allow} KUBEHENGE_E2E_LOG_SCAN=fail
        export KUBEHENGE_E2E_LOG_ALLOW KUBEHENGE_E2E_LOG_SCAN
        # shellcheck disable=SC2310 # the subshell's status is the result.
        scan_cluster "${prefix}" getter
        # shellcheck disable=SC2310
        scan_report lane.sh
    ) 2>&1) && got=pass || got=fail
    [ "${got}" = fail ] || [ ! -s "${work}/scan/log-scan-lane.sh.reported" ] || got=report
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
log='2026-01-01T00:00:00Z E0101 00:00:00.000000 1 main.go:1] "Lost connection"'
run "an outside component's error" report
run "an outside component's error the lane allows" pass 'lane.sh | m:* | log: .*Lost connection | on purpose'
log='2026-01-01T00:00:00Z E0101 00:00:00.000000 1 main.go:1] "GRPC error" err="zone must be provided"'
run "a capacity request for a node without its zone" fail
kubehenge_pods=$(printf '%s' "${pods}" | sed 's/"namespace":"ns"/"namespace":"kubehenge-system"/')
outside_pods=${pods}
pods=${kubehenge_pods}
run "Kubehenge's own error" fail
log='2026-01-01T00:00:00Z {"time":"2026-01-01T00:00:00Z","level":"ERROR","msg":"lost"}'
run "the slog error of a Kubehenge pod" fail
log='2026-01-01T00:00:00Z E0101 00:00:00.000000 1 main.go:1] "GRPC error" err="zone must be provided"'
pods=$(printf '%s' "${outside_pods}" | jq '.items[0].status.containerStatuses[0].name = "kubehenge-csi-proxy"')
run "the error of Kubehenge's container in an outside pod" fail
pods=${outside_pods}
log='ok'
events='{"items":[{"type":"Warning","reason":"BackOff","message":"x","count":3,"involvedObject":{"kind":"Pod","namespace":"ns","name":"app"}}]}'
run "a Warning event" report
events='{"items":[{"type":"Warning","reason":"RemovingProxmoxFailed","message":"x","count":1,"involvedObject":{"kind":"Cluster","namespace":"team","name":"c"}}]}'
prefix=management
run "a Warning event on a cluster" fail
prefix=m
events='{"items":[{"type":"Warning","reason":"VolumeCopyFailed","message":"x","count":1,"involvedObject":{"kind":"Pod","namespace":"kube-system","name":"csi"}}]}'
run "a Warning event of Kubehenge's on a pod" fail
events='{"items":[]}'
pods=$(printf '%s' "${pods}" | jq '.items[0].status.containerStatuses[0].restartCount = 1')
run "one restart" report
pods=$(printf '%s' "${pods}" | jq '.items += [.items[0] | .metadata.name = "app-abcde-klmno"]')
run "one restart of each of two pods" report
pods=$(printf '%s' "${pods}" | jq '.items |= .[:1] | .items[0].status.containerStatuses[0].lastState.terminated.reason = "OOMKilled"')
run "a memory kill" fail
pods=$(printf '%s' "${pods}" | jq 'del(.items[0].status.containerStatuses[0].lastState) | .items[0].status.containerStatuses[0].restartCount = 2')
run "a second restart" fail
KUBEHENGE_E2E_RESTARTS=report
export KUBEHENGE_E2E_RESTARTS
run "a second restart on a host that starves its guests" report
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
pods=$(printf '%s' "${pods}" | jq '.items[0].metadata.namespace = "kubehenge-system"')
run "an alternation in a pattern" pass 'lane.sh | m:* | log: .*(refused|reset) | on purpose'
run "the error of a controller line, past its fields" fail 'lane.sh | m:* | log: .*dial tcp: reset | on purpose'
run "the error of a controller line, named" pass 'lane.sh | m:* | log: .*dial tcp: refused | on purpose'
pods=$(printf '%s' "${pods}" | jq '.items[0].metadata.namespace = "ns"')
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
pods='{"items":[{"metadata":{"namespace":"kubehenge-system","name":"kubehenge-controller-abcde-fghij","ownerReferences":[{"kind":"ReplicaSet","name":"kubehenge-controller-abcde"}]},
  "status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}],"containerStatuses":[{"name":"controller","restartCount":0,"state":{"running":{}}}]}}]}'
prefix=management
log=ok
run "the management cluster's controller with a log" pass
log=
run "the management cluster's controller with an empty log" fail
prefix=m
run "another cluster's empty log" pass
prefix=management
pods=$(printf '%s' "${pods}" | jq '.items[0].status.phase = "Succeeded" | .items[0].status.containerStatuses[0].state = {"terminated":{"exitCode":0}}')
run "an ended controller's empty log" pass
prefix=m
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
# The slog lines of Kubehenge's own programs, in the interface's log and the appliance's journal.
# text &lt;what&gt; &lt;expected: pass|fail&gt; &lt;lane&gt; &lt;interface|appliance&gt; &lt;line&gt;, against the real allow-list.
text() {
    work=$(mktemp -d -p "${base}")
    printf '%s\n' "$5" > "${work}/log"
    result=$( (
        KUBEHENGE_E2E_LOG_ALLOW=${here}/../e2e/log-allow.txt KUBEHENGE_E2E_LOG_SCAN=fail
        export KUBEHENGE_E2E_LOG_ALLOW KUBEHENGE_E2E_LOG_SCAN
        # shellcheck disable=SC2329 # scan_journal calls it, and the file stands in for the container's journal.
        pct() { cat "${work}/log"; }
        # shellcheck disable=SC2310 # the subshell's status is the result.
        if [ "$4" = appliance ]; then scan_journal 900; else scan_text "$4" "${work}/log"; fi
        # shellcheck disable=SC2310
        scan_report "$3"
    ) 2>&1) && got=pass || got=fail
    if [ "${got}" = "$2" ]; then
        passes=$((passes + 1))
    else
        printf 'FAIL: %s should %s, said: %s\n' "$1" "$2" "${result}"
        failures=$((failures + 1))
    fi
}
slog='{"time":"2026-01-01T00:00:00.1Z","level":"ERROR","msg":"apply failed","error":"boom","requestId":"a1"}'
journal="2026-01-01T00:00:00+00:00 host kubehenge[12]: ${slog}"
text "an error in the interface's log" fail lane interface "${slog}"
text "an error in the appliance's journal" fail appliance appliance "${journal}"
text "an information line in the journal" pass appliance appliance "$(printf '%s' "${journal}" | sed 's/ERROR/INFO/')"
unreachable=$(printf '%s' "${journal}" | sed 's/apply failed/headlamp'"'"'s actions/; s/boom/dial tcp 192.0.2.1:6443: connect: connection refused/')
text "the API away while the lane takes it away" pass appliance appliance "${unreachable}"
text "the API away in a lane that does not" fail management-cluster-upgrade appliance "${unreachable}"
# One finding for lines that differ in time, process and request alone, first seen at the earliest.
work=$(mktemp -d -p "${base}")
printf '%s\n' "${slog}" > "${work}/log"
printf '%s\n' "${slog}" | sed 's/00\.1Z/02.5Z/; s/"a1"/"b2"/' >> "${work}/log"
printf '# none\n' > "${work}/allow"
(
    KUBEHENGE_E2E_LOG_ALLOW=${work}/allow KUBEHENGE_E2E_LOG_SCAN=warn
    export KUBEHENGE_E2E_LOG_ALLOW KUBEHENGE_E2E_LOG_SCAN
    # shellcheck disable=SC2310
    scan_text interface "${work}/log"
    # shellcheck disable=SC2310
    scan_report lane
) > "${work}/out" 2>&1 || fail "scanning the interface's log failed"
grep -q '^FINDING: interface | log | .*| x2 | first 2026-01-01T00:00:00.1Z$' "${work}/out" || fail "the same error twice is not one finding: $(cat "${work}/out")"
mkdir -p "${base}/in/e2e-log-scan-a" "${base}/in/e2e-log-scan-b"
printf 'm:ns/app/c\tlog\tLost connection\t1\t\n' | tee "${base}/in/e2e-log-scan-a/log-scan.reported" "${base}/in/e2e-log-scan-a/log-scan-lane.reported" > "${base}/in/e2e-log-scan-b/log-scan.reported"
reported=$("${here}/../e2e/ci/reported.sh" "${base}/in" | cut -f1 | tr '\n' ' ')
[ "${reported}" = "a b " ] || fail "the list of a run's reported lines names the lanes: ${reported}"
printf '%d passed, %d failed\n' "${passes}" "${failures}"
[ "${failures}" -eq 0 ]

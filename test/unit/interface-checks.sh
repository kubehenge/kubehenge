#!/bin/sh
# Unit test of the interface checks (test/e2e/interface-checks.sh): a healthy interface passes, and
# each fault a user has seen on a page fails the check, naming what it expected and what it saw.
#
#   test/unit/interface-checks.sh
set -eu

here=$(dirname "$0")
work=$(mktemp -d)
trap 'rm -rf "${work}"' EXIT
# The lane's own fail, which exits the subshell a check runs in.
fail() {
    printf 'FAIL: %s\n' "$*" >&2
    exit 1
}
step() { :; }
# The lane's until_true tries once here: the answers are fixed, so a retry would only wait.
until_true() {
    what=$2 seen=
    shift 2
    "$@" || fail "timed out: ${what}${seen:+; last seen: ${seen}}"
}
# shellcheck source=../e2e/interface-checks.sh
. "${here}/../e2e/interface-checks.sh"

# checks_fetch answers from ${work}/api/<path with / as _>.
checks_fetch() {
    fetched=$(printf '%s' "$1" | tr / _)
    cat "${work}/api/${fetched}"
}
mkdir "${work}/api"

passes=0 failures=0
# passes <what> <check>: the check passes.
# fails <what> <check> <text>: the check fails, and its message holds the text.
passes() {
    if out=$( (eval "$2") 2>&1); then
        passes=$((passes + 1))
    else
        printf 'FAIL: %s should pass, said: %s\n' "$1" "${out}"
        failures=$((failures + 1))
    fi
}
fails() {
    if out=$( (eval "$2") 2>&1); then
        printf 'FAIL: %s should fail\n' "$1"
        failures=$((failures + 1))
    else
        case "${out}" in
            *"$3"*) passes=$((passes + 1)) ;;
            *)
                printf 'FAIL: %s said %s, not %s\n' "$1" "${out}" "$3"
                failures=$((failures + 1))
                ;;
        esac
    fi
}

cluster='{"namespace":"ns","name":"c","deleting":false,"available":true,"paused":false,"phase":"Provisioned",
  "controlPlane":{"desired":1,"ready":1,"available":1,"upToDate":1},"workers":{"desired":2,"ready":2,"available":2,"upToDate":2},
  "conditions":[{"type":"Available","status":"True"},{"type":"Paused","status":"False"}]}'
healthy() {
    printf '[%s]' "${cluster}" > "${work}/api/_api_clusters"
    echo '[{"namespace":"ns","name":"c","verdict":"healthy","attention":[]}]' > "${work}/api/_api_fleet_health"
    echo '{"verdict":"healthy","nodes":{"items":[]},"pods":{"items":[]},"volumes":{"items":[]},"events":{"items":[]},
      "addons":{"items":[{"name":"x","ready":true,"status":"deployed"}]},"pools":{"items":[{"name":"md-0","desired":2,"ready":2}]},
      "healthChecks":{"items":[{"name":"w","expected":2,"healthy":2}]},"controlPlane":{"conditions":[]}}' > "${work}/api/_api_clusters_ns_c_health"
    echo '{"enabled":false,"reachable":false,"attention":[]}' > "${work}/api/_api_clusters_ns_c_backups"
    echo '{"entries":[{"what":"created cluster","failed":false}]}' > "${work}/api/_api_activity"
    echo '{"templates":[{"vmid":100,"name":"kubehenge-rke2-almalinux-10-build-1","line":"kubehenge-rke2-almalinux-10","build":"build-1",
      "built":"2026-01-01T00:00:00Z","nodeOS":"AlmaLinux 10","inUse":"c","hardware":{"cpuType":"host"}}],"down":[]}' > "${work}/api/_api_templates"
    echo '{"version":"0.5.9","available":["0.5.9"],"settings":{}}' > "${work}/api/_api_appliance_upgrades"
    echo '{"answers":true,"nodes":[{"name":"n","ready":true}],"controllers":[{"namespace":"a","name":"b","ready":1,"wanted":1}],"etcd":{"healthy":1,"members":1}}' > "${work}/api/_api_setup_health"
    echo '{}' > "${work}/api/_api_appliance_etcd-backups"
}
healthy
passes "a healthy interface" interface_checks

healthy
red=$(printf '%s' "${cluster}" | jq '.available = false | .workers.ready = 1')
printf '[%s]' "${red}" > "${work}/api/_api_clusters"
fails "a healthy cluster shown red" checks_clusters "expected Available"
fails "a worker short" checks_clusters "expected 2 workers ready"

healthy
unready=$(printf '%s' "${cluster}" | jq '.conditions += [{"type":"MachinesReady","status":"False","reason":"NotReady","message":"no template"}]')
printf '[%s]' "${unready}" > "${work}/api/_api_clusters"
fails "a condition false" checks_clusters "expected condition MachinesReady true, saw False"

healthy
echo '[{"namespace":"ns","name":"c","verdict":"degraded","attention":[{"severity":"error","section":"nodes","what":"worker down"}]}]' > "${work}/api/_api_fleet_health"
fails "something needing attention" "checks_clusters; checks_health" "expected the verdict healthy, saw degraded"
KUBEHENGE_E2E_ATTENTION_OK='worker down' fails "an allowed item still has the verdict" "checks_clusters; checks_health" "saw degraded"

healthy
echo '[{"namespace":"ns","name":"c","verdict":"healthy","attention":[{"severity":"warning","section":"pods","what":"pod restarted"}]}]' > "${work}/api/_api_fleet_health"
fails "an item the lane did not cause" "checks_clusters; checks_health" "saw warning in pods: pod restarted"
KUBEHENGE_E2E_ATTENTION_OK='pod restarted' passes "an item the lane caused" "checks_clusters; checks_health"

healthy
jq '.addons.items[0].ready = false | .addons.items[0].status = "failed"' "${work}/api/_api_clusters_ns_c_health" > "${work}/x" && mv "${work}/x" "${work}/api/_api_clusters_ns_c_health"
fails "an add-on not deployed" "checks_clusters; checks_health" "expected add-on x deployed, saw failed"

healthy
echo '{"templates":[{"vmid":100,"name":"t","line":"kubehenge-talos-1","nodeOS":"AlmaLinux 10","inUse":"c","hardware":{}}],"down":[]}' > "${work}/api/_api_templates"
fails "an AlmaLinux template on the Talos line" "checks_clusters; checks_templates" "expected a node OS exactly when its line is Talos"
echo '{"templates":[{"vmid":100,"name":"t-build-1","line":"t","build":"build-1","built":"2026-01-01T00:00:00Z","nodeOS":"AlmaLinux 10","hardware":{}}],"down":[]}' > "${work}/api/_api_templates"
fails "a template used by none" "checks_clusters; checks_templates" "Used by none"

healthy
echo '{"version":"0.5.9","error":"404 Not Found"}' > "${work}/api/_api_appliance_upgrades"
fails "the release check answering 404" checks_administration "expected the release check to answer, saw: 404 Not Found"

healthy
export KUBEHENGE_E2E_ACTIVITY=scaled
fails "an activity entry the lane made missing" checks_activity "expected an entry with scaled"

printf '%d passed, %d failed\n' "${passes}" "${failures}"
[ "${failures}" -eq 0 ]

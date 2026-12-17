#!/bin/sh
# What a signed-in user sees, read from the interface's own API and asserted whole. A lane sources
# this file after common.sh and calls interface_checks once its main steps are done.
#
# The lane defines checks_fetch <path>, which prints the body of a signed-in GET of the interface
# and fails on a status that is not 2xx. Every check names what it expected and what it saw.
#
#   KUBEHENGE_E2E_ATTENTION_OK    an extended regular expression: Needs-attention items whose text
#                                 matches it are ones the lane caused on purpose.
#   KUBEHENGE_E2E_ACTIVITY        words of Activity entries the lane's own actions made, separated
#                                 by |, each of which must appear in the feed. Unset, none.
#   KUBEHENGE_E2E_APPLIANCE_PAGES false where the interface has no Templates or Administration
#                                 (the standalone kubehenge serve). Default true.

# shellcheck disable=SC2154,SC2016 # the lane's variables, and jq's.

# checks_fetch_appliance <path>: a GET as the administrator the appliance lanes signed in (admin.jar).
checks_fetch_appliance() {
    curl -sS --fail-with-body --cacert "${ca}" -b "${work}/admin.jar" "${ui}$1"
}

# checks_problems <what> <file> <jq filter>: fails with every line the filter prints.
checks_problems() {
    checks_found=$(jq -r "$3" "$2") || {
        checks_seen=$(head -c 300 "$2") || true
        fail "$1: the answer is not what the check reads: ${checks_seen}"
    }
    [ -z "${checks_found}" ] || fail "$1:
${checks_found}"
}

# checks_get <name> <path>: reads the path into ${work}/checks-<name>.json.
checks_get() {
    checks_fetch "$2" > "${work}/checks-$1.json" || {
        checks_seen=$(head -c 300 "${work}/checks-$1.json") || true
        fail "reading $2 as a signed-in user failed: ${checks_seen}"
    }
}

# checks_clusters: every cluster is available, its machines up as many as wanted, its conditions true.
# Cluster API sums up a cluster's machines a little after they change, such as a worker the lane has
# just deleted, so the list is read again until it holds or the time is up.
checks_clusters() {
    until_true 300 "every cluster in the interface's list healthy" checks_clusters_healthy
    jq -r '.[] | select(.deleting | not) | "\(.namespace)/\(.name)"' "${work}/checks-clusters.json" | tr -d '\r' > "${work}/checks-names"
}

# checks_clusters_healthy: whether the list holds no unhealthy cluster, with what it found in ${seen}.
checks_clusters_healthy() {
    checks_get clusters /api/clusters
    # The conditions left out are those Cluster API reports as false when nothing is wrong.
    seen=$(jq -r '
        .[] | select(.deleting | not) | . as $c
        | (if .available then empty else "\($c.namespace)/\($c.name): expected Available, saw phase \(.phase)" end),
          (if (.controllerError // "") == "" then empty else "\($c.namespace)/\($c.name): expected no controller error, saw \(.controllerError)" end),
          (if (.stalled // "") == "" then empty else "\($c.namespace)/\($c.name): expected no stall, saw \(.stalled)" end),
          (if .paused then "\($c.namespace)/\($c.name): expected it not paused" else empty end),
          (if .controlPlane.ready == .controlPlane.desired and .controlPlane.available == .controlPlane.desired
            then empty else "\($c.namespace)/\($c.name): expected \(.controlPlane.desired) control planes ready, saw \(.controlPlane.ready) ready and \(.controlPlane.available) available" end),
          (if .workers.ready == .workers.desired and .workers.available == .workers.desired and .workers.upToDate == .workers.desired
            then empty else "\($c.namespace)/\($c.name): expected \(.workers.desired) workers ready, available and up to date, saw \(.workers.ready), \(.workers.available) and \(.workers.upToDate)" end),
          (.conditions[] | select(.status != "True" and (.type | IN("Paused", "Deleting", "RollingOut", "ScalingUp", "ScalingDown", "Remediating", "MachinesStalled") | not))
            | "\($c.namespace)/\($c.name): expected condition \(.type) true, saw \(.status) (\(.reason // "no reason"): \(.message // "no message"))")' "${work}/checks-clusters.json") || {
        checks_seen=$(head -c 300 "${work}/checks-clusters.json") || true
        fail "a cluster in the interface's list: the answer is not what the check reads: ${checks_seen}"
    }
    [ -z "${seen}" ]
}

# checks_fleet_calm: whether the fleet's Needs-attention list holds nothing the lane did not cause,
# with what it holds in ${seen}. Pods on a worker the lane has just replaced start a little later.
checks_fleet_calm() {
    checks_get fleet /api/fleet/health
    seen=$(jq -r --arg ok "${KUBEHENGE_E2E_ATTENTION_OK:-^$}" '.[] | . as $f
        | (if .verdict == "healthy" then empty else "\(.namespace)/\(.name): expected the verdict healthy, saw \(.verdict)" end),
          (.attention[] | select((.what + " " + (.message // "")) | test($ok) | not)
            | "\($f.namespace)/\($f.name): expected nothing to need attention, saw \(.severity) in \(.section): \(.what) \(.message // "")")' \
        "${work}/checks-fleet.json") || fail "the Needs-attention list is not what the check reads"
    [ -z "${seen}" ]
}

# checks_health: the fleet's Needs-attention list and each cluster's own Health page.
checks_health() {
    until_true 300 "nothing the lane did not cause in the Needs-attention list" checks_fleet_calm
    while read -r checks_cluster; do
        [ -n "${checks_cluster}" ] || continue
        checks_get health "/api/clusters/${checks_cluster}/health"
        checks_problems "${checks_cluster}'s Health page" "${work}/checks-health.json" '
            (if .verdict == "healthy" then empty else "expected the verdict healthy, saw \(.verdict)" end),
            ([.nodes, .pods, .volumes, .addons, .pools, .healthChecks, .events][] | select((.error // "") != "") | "expected every section to read, saw the error: \(.error)"),
            ((.controlPlane.error // "") | select(. != "") | "expected the control plane to read, saw the error: \(.)"),
            (.addons.items[] | select(.ready | not) | "expected add-on \(.name) deployed, saw \(.status): \(.message // "no message")"),
            (.pools.items[] | select(.ready != .desired or .rollingOut) | "expected pool \(.name) to have \(.desired) ready, saw \(.ready), rolling out \(.rollingOut)"),
            (.healthChecks.items[] | select(.healthy != .expected and (.allowed | not)) | "expected health check \(.name) to have \(.expected) healthy, saw \(.healthy): \(.message // "")")'
    done < "${work}/checks-names"
}

# checks_templates: each template has its node OS, line and hardware, and a used template says so.
checks_templates() {
    checks_get templates /api/templates
    checks_problems "the Templates page" "${work}/checks-templates.json" '
        (if (.job.state // "") == "failed" then "expected no failed template job, saw: \(.job.error // "")" else empty end),
        (if (.down | length) == 0 then empty else "expected no template on a down node, saw \(.down | length)" end),
        (.templates[] | . as $t
            | (if ($t.line | test("talos")) == (($t.nodeOS // "") == "") then empty
               else "template \($t.vmid) \($t.name): expected a node OS exactly when its line is Talos, saw line \($t.line) and node OS \($t.nodeOS // "none")" end),
              (if ($t.line | test("talos")) or $t.hardware != null then empty else "template \($t.vmid) \($t.name): expected recorded hardware, saw none" end),
              (if ($t.line | test("talos")) or (($t.build // "") != "" and $t.built != null) then empty else "template \($t.vmid) \($t.name): expected a build tag and time, saw build \($t.build // "none")" end))'
    if [ -s "${work}/checks-names" ]; then
        checks_problems "the Templates page does not say a cluster uses a template" "${work}/checks-templates.json" '
            if [.templates[] | select((.inUse // "") != "")] | length > 0 then empty
            else "expected a template used by the cluster, saw Used by none on all \(.templates | length)" end'
    fi
}

# checks_administration: the version, an update check that answers, and the management cluster's health.
checks_administration() {
    checks_get upgrades /api/appliance/upgrades
    checks_problems "Administration's updates" "${work}/checks-upgrades.json" '
        (if (.version // "") == "" then "expected the appliance version, saw none" else empty end),
        (if (.error // "") == "" then empty else "expected the release check to answer, saw: \(.error)" end),
        (if (.status.state // "") == "failed" then "expected no failed upgrade, saw: \(.status.error // "")" else empty end)'
    # A management cluster just restored has its controllers start again after the API answers.
    until_true 300 "the management cluster's health in Administration" checks_management_healthy
    checks_get etcd-backups /api/appliance/etcd-backups
}

# checks_management_healthy: whether the management cluster answers with its nodes, controllers and
# etcd members healthy, with what it found in ${seen}.
checks_management_healthy() {
    checks_get management /api/setup/health
    seen=$(jq -r '
        (if .answers then empty else "expected the management cluster to answer, saw: \(.error // "no answer")" end),
        (.nodes[]? | select(.ready | not) | "expected node \(.name) ready, saw: \(.message // "not ready")"),
        (.controllers[]? | select(.ready != .wanted) | "expected \(.wanted) of \(.namespace)/\(.name) ready, saw \(.ready)"),
        (if .etcd == null or .etcd.healthy == .etcd.members then empty else "expected \(.etcd.members) etcd members healthy, saw \(.etcd.healthy)" end)' "${work}/checks-management.json") || {
        checks_seen=$(head -c 300 "${work}/checks-management.json") || true
        fail "Administration's management cluster health: the answer is not what the check reads: ${checks_seen}"
    }
    [ -z "${seen}" ]
}

# checks_backups: each cluster's Backups tab reads, and reaches its target where backups are on.
checks_backups() {
    while read -r checks_cluster; do
        [ -n "${checks_cluster}" ] || continue
        checks_get backups "/api/clusters/${checks_cluster}/backups"
        checks_problems "${checks_cluster}'s Backups tab" "${work}/checks-backups.json" '
            (if .enabled and (.reachable | not) then "expected the backup target reachable, saw: \(.message // "no message")" else empty end),
            (.attention[]? | select(.severity == "error") | "expected no backup error, saw \(.what) \(.message // "")")'
    done < "${work}/checks-names"
}

# checks_activity: the feed answers and holds what the lane did, as KUBEHENGE_E2E_ACTIVITY says.
checks_activity() {
    checks_get activity /api/activity
    checks_problems "Activity" "${work}/checks-activity.json" '
        (if (.error // "") == "" then empty else "expected the activity feed to read, saw: \(.error)" end)'
    for checks_what in $(printf '%s' "${KUBEHENGE_E2E_ACTIVITY:-}" | tr '|' ' '); do
        checks_problems "Activity does not show ${checks_what}" "${work}/checks-activity.json" \
            "if any(.entries[]; (.what | ascii_downcase | contains(\"${checks_what}\")) and (.failed | not)) then empty
             else \"expected an entry with ${checks_what}, saw \\(.entries | map(.what) | unique | join(\", \"))\" end"
    done
}

# interface_checks: all of them, for the clusters there are.
interface_checks() {
    step "the interface, as a signed-in user sees it"
    checks_clusters
    checks_health
    checks_backups
    checks_activity
    if [ "${KUBEHENGE_E2E_APPLIANCE_PAGES:-true}" = true ]; then
        checks_templates
        checks_administration
    fi
}

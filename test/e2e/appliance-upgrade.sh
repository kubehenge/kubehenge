#!/bin/sh
set -eu

usage="usage: $0 <published install.sh> <published release> <release> <settings>"
published_install=${1:?${usage}} published=${2:?${usage}} release=${3:?${usage}} settings=${4:?${usage}}
here=$(dirname "$0")
# shellcheck source=common.sh
. "${here}/common.sh"
# shellcheck source=interface-checks.sh
. "${here}/interface-checks.sh"
# shellcheck source=log-scan.sh
. "${here}/log-scan.sh"
# shellcheck source=assistant-checks.sh
. "${here}/assistant-checks.sh"
checks_fetch() { checks_fetch_appliance "$@"; }
ctid=${KUBEHENGE_E2E_APPLIANCE_ID:?} address=${KUBEHENGE_E2E_APPLIANCE_ADDRESS:?}
: "${KUBEHENGE_E2E_GATEWAY:?}" "${KUBEHENGE_E2E_DNS:?}"
controller_image=${KUBEHENGE_E2E_CONTROLLER_IMAGE:?}
: "${KUBEHENGE_E2E_NODE:?}" "${KUBEHENGE_E2E_ENDPOINT:?}" "${KUBEHENGE_E2E_ADDRESSES:?}" "${KUBEHENGE_E2E_PREFIX:?}"
cluster_name=e2e-upgrade
cluster_version=${KUBEHENGE_E2E_FROM:-v1.36.5}+rke2r1
install=${here}/../../appliance/install.sh
ip=${address%/*}
ui=https://${ip}
ca=/etc/pve/pve-root-ca.pem
admin=kubehenge-e2e-admin@pve
password=$(head -c 18 /dev/urandom | base64 | tr -d '/+=')
passphrase=$(head -c 24 /dev/urandom | base64 | tr -d '/+=')
work=$(mktemp -d)

finish() {
    status=$?
    if [ "${status}" -ne 0 ] && pct status "${ctid}" > /dev/null 2>&1; then
        echo "-- the appliance's log" >&2
        pct exec "${ctid}" -- journalctl -u kubehenge.service -n 100 --no-pager >&2 || true
    fi
    [ "${status}" -eq 0 ] || stuck_state
    # shellcheck disable=SC2310 # the cleanup goes on whatever the patch does
    [ -z "${pool_paused:-}" ] || pool_pause false || true
    pvesh delete "/access/users/${admin}" > /dev/null 2>&1 || true
    rm -rf "${work}"
}
trap finish EXIT

management_vms() {
    list '.[] | select(.type == "qemu" and ((.tags // "" | split(";")) | index("backups") | not)) | "\(.node) \(.vmid)"' \
        /cluster/resources --type vm > "${work}/guests"
    : > "${work}/vms"
    while read -r vm_node vmid; do
        if [ -s "${work}/management-ids" ] && ! grep -qx "${vmid}" "${work}/management-ids"; then
            continue
        fi
        if ! grep -q "^guest ${vmid} " "${work}/before"; then
            printf 'vm %s ' "${vmid}" >> "${work}/vms"
            list '"uuid " + (try (.smbios1 | capture("uuid=(?<u>[^,]+)").u) catch "none") + " macs " +
                ([to_entries[] | select(.key | test("^net[0-9]+$")) | .value | scan("(?:[0-9A-Fa-f]{2}:){5}[0-9A-Fa-f]{2}")] | sort | join(","))' \
                "/nodes/${vm_node}/qemu/${vmid}/config" >> "${work}/vms"
        fi
    done < "${work}/guests"
    sort "${work}/vms"
}

# shellcheck disable=SC2310 # a failed read is the poll's answer
nodes_ready() {
    management_get /api/v1/nodes > "${work}/nodes.json" &&
        jq -e '.items | length > 0 and all(.[]; any(.status.conditions[]?; .type == "Ready" and .status == "True"))' "${work}/nodes.json" > /dev/null
}

# shellcheck disable=SC2310 # a failed read is the poll's answer
providers_ready() {
    : > "${work}/providers.json"
    for kind in coreproviders bootstrapproviders controlplaneproviders infrastructureproviders ipamproviders addonproviders; do
        management_get "/apis/operator.cluster.x-k8s.io/v1alpha2/${kind}" >> "${work}/providers.json" || return 1
    done
    jq -es '[.[].items[]?] | length > 0 and all(.[]; .status.installedVersion == .spec.version and
        any(.status.conditions[]?; .type == "Ready" and .status == "True"))' "${work}/providers.json" > /dev/null
}

templates_built() {
    expect 200 "the templates" request "${work}/admin.jar" "${ui}/api/templates"
    jq -e '(.job.state // "") != "running" and (.job.state // "") != ""' "${work}/body" > /dev/null
}

template_offered() {
    expect 200 "the classes" request "${work}/admin.jar" "${ui}/api/classes"
    jq -e 'any(.[]; .name == "kubehenge-rke2" and (.noTemplate // "") == "")' "${work}/body" > /dev/null
}

workers_ready() {
    expect 200 "the cluster" request "${work}/admin.jar" "${ui}${cluster_path}"
    jq -e --argjson n "$1" '.available and .workers.desired == $n and .workers.ready == $n and .workers.available == $n' "${work}/body" > /dev/null
}

cluster_gone() {
    expect 200 "the clusters" request "${work}/admin.jar" "${ui}/api/clusters"
    jq -e 'length == 0' "${work}/body" > /dev/null
}

# shellcheck disable=SC2310 # a failed read is the poll's answer
attention_clear() {
    checks_fetch /api/fleet/health > "${work}/attention.json" || return 1
    seen=$(jq -r '[.[] | .attention[] | "\(.what) \(.message // "")"] | join("; ")' "${work}/attention.json")
    [ -z "${seen}" ]
}

settled() {
    if [ "$1" -ne 0 ]; then
        held_since=
        return 1
    fi
    now=$(date +%s)
    held_since=${held_since:-${now}}
    seen="${seen}; settled for $((now - held_since)) s"
    [ $((now - held_since)) -ge 120 ]
}

# shellcheck disable=SC2310 # a failed read is the poll's answer
cp_settled() {
    roll_ns=${cluster_path#/api/clusters/}
    roll_ns=${roll_ns%/*}
    if ! { management_get "/apis/cluster.x-k8s.io/v1beta2/namespaces/${roll_ns}/clusters/${cluster_name}" > "${work}/roll-cluster.json" &&
        management_get "/apis/cluster.x-k8s.io/v1beta2/namespaces/${roll_ns}/machines?labelSelector=cluster.x-k8s.io%2Fcluster-name%3D${cluster_name},cluster.x-k8s.io%2Fcontrol-plane" > "${work}/roll-machines.json"; }; then
        held_since=
        return 1
    fi
    seen=$(jq -rs '.[0].status as $s | $s.controlPlane as $c | "control plane \($c.replicas // 0) replicas, \($c.readyReplicas // 0) ready, \($c.upToDateReplicas // 0) up to date; machines " +
        ([.[1].items[] | "\(.metadata.name)\(if .metadata.deletionTimestamp then " deleting" else "" end)\(if any(.status.conditions[]?; .type == "UpToDate" and .status == "True") then "" else " not up to date" end)"] | join(", ")) +
        (if any($s.conditions[]?; .type == "TopologyReconciled" and .status == "True") then "" else "; TopologyReconciled not True" end)' \
        "${work}/roll-cluster.json" "${work}/roll-machines.json")
    status=0
    jq -es '.[0].status as $s | $s.controlPlane as $c |
        ($c.replicas // 0) > 0 and $c.replicas == $c.readyReplicas and $c.replicas == $c.upToDateReplicas and (.[1].items | length) > 0 and
        any($s.conditions[]?; .type == "TopologyReconciled" and .status == "True") and
        all(.[1].items[]; (.metadata.deletionTimestamp | not) and any(.status.conditions[]?; .type == "UpToDate" and .status == "True"))' \
        "${work}/roll-cluster.json" "${work}/roll-machines.json" > /dev/null || status=$?
    settled "${status}"
}

worker_md() {
    management_get "/apis/cluster.x-k8s.io/v1beta2/namespaces/${roll_ns}/machinedeployments?labelSelector=cluster.x-k8s.io%2Fcluster-name%3D${cluster_name},topology.cluster.x-k8s.io%2Fdeployment-name%3D${pool_name}" |
        jq -er '.items | select(length == 1) | .[0]'
}
worker_roll_in_place() {
    worker_md | jq -e '.spec.rollout.strategy.rollingUpdate | .maxSurge == 0 and .maxUnavailable == 1' > /dev/null
}

pool_pause() {
    if [ "$1" = true ]; then value='"true"'; else value=null; fi
    curl -sS --fail-with-body --cacert "${work}/management-ca.crt" --cert "${work}/management.crt" --key "${work}/management.key" -o /dev/null \
        -X PATCH -H 'Content-Type: application/merge-patch+json' -d "{\"metadata\":{\"annotations\":{\"cluster.x-k8s.io/paused\":${value}}}}" \
        "${management_api}/apis/cluster.x-k8s.io/v1beta2/namespaces/${roll_ns}/machinedeployments/${pool_md}"
}

# shellcheck disable=SC2310 # a failed read is the poll's answer
workers_settled() {
    if ! { worker_md > "${work}/roll-md.json" &&
        management_get "/apis/cluster.x-k8s.io/v1beta2/namespaces/${roll_ns}/machines?labelSelector=cluster.x-k8s.io%2Fcluster-name%3D${cluster_name},!cluster.x-k8s.io%2Fcontrol-plane" > "${work}/roll-workers.json"; }; then
        held_since=
        return 1
    fi
    seen=$(jq -rs '.[0].status as $m | "pool \($m.replicas // 0) replicas, \($m.readyReplicas // 0) ready, \($m.upToDateReplicas // 0) up to date; machines " +
        ([.[1].items[] | "\(.metadata.name)\(if .metadata.deletionTimestamp then " deleting" else "" end)\(if any(.status.conditions[]?; .type == "UpToDate" and .status == "True") then "" else " not up to date" end)"] | join(", "))' \
        "${work}/roll-md.json" "${work}/roll-workers.json")
    status=0
    jq -es '.[0].status as $m |
        ($m.replicas // 0) > 0 and $m.replicas == $m.readyReplicas and $m.replicas == $m.upToDateReplicas and (.[1].items | length) > 0 and
        all(.[1].items[]; (.metadata.deletionTimestamp | not) and any(.status.conditions[]?; .type == "UpToDate" and .status == "True"))' \
        "${work}/roll-md.json" "${work}/roll-workers.json" > /dev/null || status=$?
    settled "${status}"
}

replaced_or_kept() {
    outcome=$(jq -r --rawfile old "$2" '($old | split("\n")) as $before |
        [.items[].metadata.name as $n | $before | index($n) != null] | if all then "kept" elif any then "mixed" else "replaced" end' "$3")
    [ "${outcome}" != mixed ] || fail "some $1 machines were replaced and some kept: ${seen}"
    echo "the $1 machines were ${outcome}"
}

template_gone() {
    expect 200 "the templates" request "${work}/admin.jar" "${ui}/api/templates"
    jq -e --argjson v "$1" 'all(.templates[]; .vmid != $v)' "${work}/body" > /dev/null
}

what_runs() {
    management_vms
    management_get /api/v1/nodes > "${work}/nodes.json"
    scan_get_cluster /api/v1/nodes > "${work}/cluster-nodes.json"
    management_get "/apis/cluster.x-k8s.io/v1beta2/namespaces/${roll_ns}/machines?labelSelector=cluster.x-k8s.io%2Fcluster-name%3D${cluster_name}" > "${work}/machines.json"
    jq -r '.items[] | "node \(.metadata.name) \(.metadata.uid) boot \(.status.nodeInfo.bootID)"' "${work}/nodes.json" "${work}/cluster-nodes.json" > "${work}/running"
    jq -r '.items[] | "machine \(.metadata.name) \(.metadata.uid)"' "${work}/machines.json" >> "${work}/running"
    sort "${work}/running"
}

remove_appliance() {
    pct config "${ctid}" | grep -qx 'protection: 1' || fail "the apply left the appliance unprotected"
    pct stop "${ctid}"
    pct set "${ctid}" --protection 0
    if ! pct config "${ctid}" | grep -qx 'protection: 0'; then
        pct pending "${ctid}" >&2 || true
        fail "pct set left the protection on"
    fi
    if ! pct destroy "${ctid}" --purge; then
        pct pending "${ctid}" >&2 || true
        fail "the protection came back after pct set lifted it"
    fi
}

if pct status "${ctid}" > /dev/null 2>&1; then
    fail "container ${ctid} exists already"
fi
pvesh create /access/users --userid "${admin}" --password "${password}" > /dev/null
pveum acl modify / --users "${admin}" --roles Administrator
inventory > "${work}/before"

step "install the published release as a user does"
old=$(version_of "${published}")
new=$(version_of "${release}")
install_appliance "${published_install}" "${published}"
runs "${old}"
sign_in "${work}/admin.jar" "${admin}"
admin_csrf=${csrf}

step "set the management cluster up from the published release's interface"
setup=$(jq -c --arg p "${passphrase}" '{passphrase: $p, settings: .}' "${settings}")
expect 202 "starting the setup" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/setup" "${setup}"
until_true 3600 "the setup to end" job_ended
job_was apply succeeded true
setup_status
# shellcheck disable=SC2016 # jq's variables, not the shell's.
body_has "the published release does not record itself as having applied the management cluster" \
    --arg old "${old}" '(.upgrade.behind | not) and .upgrade.applied == $old'

step "the management cluster's VMs, as the published release made them"
management_vms > "${work}/vms-before"
[ -s "${work}/vms-before" ] || fail "the setup made no VM"
if grep -q 'uuid none\|macs $' "${work}/vms-before"; then
    cat "${work}/vms-before" >&2
    fail "a management cluster VM has no SMBIOS UUID or no network card"
fi
cat "${work}/vms-before"
awk '{print $2}' "${work}/vms-before" > "${work}/management-ids"

step "a ${cluster_name} cluster of the published release's template, built through its interface"
# An RKE2 build runs offline and takes no network. The appliance has no kubectl to read the class
# from.
body=$(jq -n --arg n "${KUBEHENGE_E2E_NODE}" --arg s "${KUBEHENGE_E2E_STORAGE:-local}" \
    '{distribution: "rke2", node: $n, storage: $s, importStorage: $s, cpuType: "host"}')
expect 202 "building the RKE2 template" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/templates" "${body}"
until_true 3600 "the template build to end" templates_built
body_is '.job.state == "succeeded" and (.templates | length) > 0' "the template build did not succeed"
until_true 60 "the interface to offer the RKE2 template to new clusters" template_offered
# The form fills in the appliance's registry mirrors, as the request does here. The run's own image,
# which the cluster's CSI proxy runs after the upgrade, is only on the run's registry.
mirrors=$(jq -c '.registryMirrors // {} | to_entries | map({registry: .key, endpoints: .value})' "${settings}")
# Cluster API wrote csi.datastoreAllocate into 0.7.0 clusters, so the upgrade must leave such a cluster changeable.
body=$(jq -n --argjson m "${mirrors}" --arg n "${cluster_name}" --arg v "${cluster_version}" --arg e "${KUBEHENGE_E2E_ENDPOINT}" --arg a "${KUBEHENGE_E2E_ADDRESSES}" \
    --arg p "${KUBEHENGE_E2E_PREFIX}" --arg g "${KUBEHENGE_E2E_GATEWAY}" --arg d "${KUBEHENGE_E2E_DNS}" --arg s "${KUBEHENGE_E2E_STORAGE:-local}" \
    --arg b "${KUBEHENGE_E2E_BRIDGE:-vmbr0}" '{name: $n, class: "kubehenge-rke2", version: $v, controlPlaneReplicas: 1, workerReplicas: 1,
        variables: ({controlPlaneEndpoint: $e, storage: $s, workerMachine: {memoryMiB: 4096}, csi: {datastoreAllocate: false},
            network: {bridge: $b, addresses: ($a | split(",")), prefix: ($p | tonumber), gateway: $g, dnsServers: ($d | split(","))}}
            + if ($m | length) > 0 then {registryMirrors: $m} else {} end)}')
expect 201 "creating the cluster" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/clusters" "${body}"
cluster_path=/api/clusters/$(jq -r '"\(.namespace)/\(.name)"' "${work}/body")
pool_name=$(jq -r '.workerPools[0].name // "md-0"' "${work}/body")
until_true 1800 "the cluster to run its machines" workers_ready 1
export KUBEHENGE_E2E_ACTIVITY=created
# The published release's interface still lists a pod the kubelet turned away at admission, which
# its Job replaced: preempted for a critical pod, or a critical pod with nothing to preempt.
KUBEHENGE_E2E_ATTENTION_OK='Preempting Preempted in order to admit critical pod|UnexpectedAdmissionError Pod was rejected: Unexpected error while attempting to recover from admission failure: preemption: ' interface_checks

step "upgrade the appliance to ${new} with install.sh --upgrade, under the running management cluster"
upgrade "${release}"
if [ "${upgraded}" -ne 0 ]; then
    cat "${work}/upgrade.log" >&2
    fail "install.sh --upgrade failed"
fi
runs "${new}"
sign_in "${work}/admin.jar" "${admin}"
admin_csrf=${csrf}
until_true 120 "the interface to find the management cluster again" ready_again
upgrade_refused "${published}" 'newer than'
setup_status
# shellcheck disable=SC2016 # jq's variables, not the shell's.
body_has "the interface does not say the management cluster runs what ${old} applied" \
    --arg old "${old}" --arg new "${new}" '.upgrade.behind and .upgrade.applied == $old and .upgrade.carried == $new'

step "a personal API token is made, answers and is deleted"
token_refused() {
    request "${work}/token.jar" -H "${header}" "${ui}/api/session"
    seen=$(cat "${work}/status")
    [ "${seen}" = 401 ]
}
for privsep in true false; do
    name=e2e-${privsep}
    body='{"name": "'"${name}"'", "privsep": '"${privsep}"'}'
    expect 201 "making an API token" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/tokens" "${body}"
    header="Authorization: PVEAPIToken=$(jq -r '.id + "=" + .secret' "${work}/body")"
    token_id=$(jq -r .id "${work}/body")
    expect 200 "the tokens" request "${work}/admin.jar" "${ui}/api/tokens"
    # shellcheck disable=SC2016 # jq's variables, not the shell's.
    body_has "the new token is not listed" --arg n "${name}" 'any(.tokens[]; .name == $n)'
    expect 200 "a call with the token" request "${work}/token.jar" -H "${header}" "${ui}/api/session"
    if [ "${privsep}" = true ]; then
        expect 403 "the activity for a token without rights" request "${work}/token.jar" -H "${header}" "${ui}/api/activity"
        pvesh delete "/access/users/${admin}/token/${token_id#*!}"
        until_true 75 "the interface to refuse a token deleted in Proxmox VE" token_refused
    else
        expect 200 "the activity for a token with its user's rights" request "${work}/token.jar" -H "${header}" "${ui}/api/activity"
        expect 204 "deleting the token" delete "${work}/admin.jar" "${admin_csrf}" "${ui}/api/tokens/${name}"
    fi
done

step "the running cluster grows by a worker after the appliance upgrade"
body='{"workerPools": {"'"${pool_name}"'": 2}}'
expect 200 "scaling the workers to 2" request "${work}/admin.jar" -X PATCH -H 'Content-Type: application/json' -H "X-Kubehenge-CSRF: ${admin_csrf}" -d "${body}" "${ui}${cluster_path}"
until_true 1800 "the second worker ready" workers_ready 2
export KUBEHENGE_E2E_ACTIVITY=created
interface_checks
body='{"workerPools": {"'"${pool_name}"'": 1}}'
expect 200 "scaling the workers back to 1" request "${work}/admin.jar" -X PATCH -H 'Content-Type: application/json' -H "X-Kubehenge-CSRF: ${admin_csrf}" -d "${body}" "${ui}${cluster_path}"
until_true 1800 "the cluster back to one worker" workers_ready 1

step "the cluster's worker pool replaces its machine in place during a roll"
management_credentials
roll_ns=${cluster_path#/api/clusters/}
roll_ns=${roll_ns%/*}
management_get "/apis/cluster.x-k8s.io/v1beta2/namespaces/${roll_ns}/clusters/${cluster_name}" > "${work}/roll-cluster.json"
patch=$(jq -ce --arg p "${pool_name}" '(.spec.topology.workers.machineDeployments | map(.name) | index($p)) as $i | if $i == null then empty else
    [{op: "test", path: "/spec/topology/workers/machineDeployments/\($i)/name", value: $p},
     {op: "add", path: "/spec/topology/workers/machineDeployments/\($i)/rollout", value: {strategy: {type: "RollingUpdate", rollingUpdate: {maxSurge: 0, maxUnavailable: 1}}}}] end' \
    "${work}/roll-cluster.json") || fail "the cluster has no pool ${pool_name}"
curl -sS --fail-with-body --cacert "${work}/management-ca.crt" --cert "${work}/management.crt" --key "${work}/management.key" -o /dev/null \
    -X PATCH -H 'Content-Type: application/json-patch+json' -d "${patch}" \
    "${management_api}/apis/cluster.x-k8s.io/v1beta2/namespaces/${roll_ns}/clusters/${cluster_name}" || fail "setting the worker rollout failed"
until_true 300 "the worker rollout to reach the MachineDeployment" worker_roll_in_place
management_get "/apis/cluster.x-k8s.io/v1beta2/namespaces/${roll_ns}/machines?labelSelector=cluster.x-k8s.io%2Fcluster-name%3D${cluster_name},cluster.x-k8s.io%2Fcontrol-plane" |
    jq -r '.items[].metadata.name' > "${work}/cp-before"
[ -s "${work}/cp-before" ] || fail "the cluster has no control plane Machine"
management_get "/apis/cluster.x-k8s.io/v1beta2/namespaces/${roll_ns}/machines?labelSelector=cluster.x-k8s.io%2Fcluster-name%3D${cluster_name},!cluster.x-k8s.io%2Fcontrol-plane" |
    jq -r '.items[].metadata.name' > "${work}/wk-before"
[ -s "${work}/wk-before" ] || fail "the cluster has no worker Machine"
# shellcheck disable=SC2310 # a failed read fails the test
pool_md=$(worker_md | jq -r '.metadata.name') || fail "the pool's MachineDeployment is not there"
pool_paused=1
# shellcheck disable=SC2310 # a failed patch fails the test
pool_pause true || fail "pausing the worker pool failed"

step "upgrade the management cluster to what ${new} carries"
setup_status
body=$(jq -c --arg p "${passphrase}" --arg image "${controller_image}" '{passphrase: $p, settings: (.settings + {controllerImage: $image})}' "${work}/body")
expect 202 "upgrading the management cluster" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/setup" "${body}"
until_true 3600 "the management cluster's upgrade to end" job_ended
job_was apply succeeded true
# shellcheck disable=SC2016 # jq's variables, not the shell's.
body_has "the management cluster is not recorded as applied by ${new}" \
    --arg new "${new}" '(.upgrade.behind | not) and .upgrade.applied == $new'

step "no VM replaced, no network card re-created, and the management cluster healthy"
management_vms > "${work}/vms-after"
if ! diff "${work}/vms-before" "${work}/vms-after" >&2; then
    fail "the management cluster's VMs changed (< before the upgrade, > after it)"
fi
backups_vm=$(list '[.[] | select((.tags // "" | split(";")) | index("backups"))] | if length == 1 then "\(.[0].node) \(.[0].vmid)" else "" end' \
    /cluster/resources --type vm)
[ -n "${backups_vm}" ] || fail "the upgrade left the management cluster without one backup volume VM"
backups_vm_ok=$(list '.protection == 1 and ([keys[] | select(test("^net[0-9]+$"))] | length) == 0' \
    "/nodes/${backups_vm% *}/qemu/${backups_vm#* }/config")
[ "${backups_vm_ok}" = true ] || fail "the backup volume's VM is unprotected or has a network card"
management_credentials
step "the cluster's control plane has settled, its machines replaced or kept"
held_since=
until_true 900 "the control plane of ${cluster_name} to settle" cp_settled
replaced_or_kept "control plane" "${work}/cp-before" "${work}/roll-machines.json"
# shellcheck disable=SC2310 # a failed read fails the test
worker_roll_in_place || fail "the topology reverted the worker rollout"
step "the worker pool has settled, its machines replaced or kept"
# shellcheck disable=SC2310 # a failed patch fails the test
pool_pause false || fail "resuming the worker pool failed"
pool_paused=
held_since=
until_true 900 "the worker pool of ${cluster_name} to settle" workers_settled
replaced_or_kept worker "${work}/wk-before" "${work}/roll-workers.json"
step "the Needs-attention list is empty"
until_true 300 "the Needs-attention list to empty" attention_clear
interface_checks
until_true 600 "every node of the management cluster Ready" nodes_ready
until_true 900 "every provider of the management cluster Ready at its version" providers_ready

step "the cluster from the published release, with its csi variable, still takes changes"
management_get "/apis/cluster.x-k8s.io/v1beta2/namespaces/${roll_ns}/clusters/${cluster_name}" > "${work}/roll-cluster.json"
jq -e 'any(.spec.topology.variables[]; .name == "csi" and .value.datastoreAllocate == false)' "${work}/roll-cluster.json" > /dev/null ||
    fail "the cluster's csi variable lost datastoreAllocate"
for paused in true false; do
    expect 200 "setting paused to ${paused}" request "${work}/admin.jar" -X PATCH -H 'Content-Type: application/json' -H "X-Kubehenge-CSRF: ${admin_csrf}" -d "{\"paused\": ${paused}}" "${ui}${cluster_path}"
done
scan_cluster management scan_get_admin
curl -sS --fail-with-body --cacert "${ca}" -b "${work}/admin.jar" -o "${work}/cluster.kubeconfig" "${ui}${cluster_path}/kubeconfig" ||
    fail "the interface gave no kubeconfig for the cluster: $(head -c 300 "${work}/cluster.kubeconfig" || true)"
# The appliance has no kubectl, so the cluster's API is read with curl and the kubeconfig's own keys.
kubeconfig_field certificate-authority-data "${work}/cluster.kubeconfig" | base64 -d > "${work}/cluster-ca.crt"
kubeconfig_field client-certificate-data "${work}/cluster.kubeconfig" | base64 -d > "${work}/cluster.crt"
kubeconfig_field client-key-data "${work}/cluster.kubeconfig" | base64 -d > "${work}/cluster.key"
cluster_api=$(kubeconfig_field server "${work}/cluster.kubeconfig")
scan_get_cluster() {
    curl -sS --fail --cacert "${work}/cluster-ca.crt" --cert "${work}/cluster.crt" --key "${work}/cluster.key" "${cluster_api}$1"
}
scan_cluster cluster scan_get_cluster
scan_report "$(basename "$0" .sh)"

step "an export, imported into the appliance installed again, finds the management cluster, its cluster and the sign-in"
what_runs > "${work}/running-before"
export_passphrase=$(head -c 24 /dev/urandom | base64 | tr -d '/+=')
body=$(jq -n --arg p "${passphrase}" --arg e "${export_passphrase}" '{passphrase: $p, exportPassphrase: $e}')
expect 200 "exporting the appliance's state" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/appliance/export" "${body}"
base64 -w0 "${work}/body" > "${work}/export.b64"
remove_appliance
install_appliance "${install}" "${release}"
runs "${new}"
sign_in "${work}/admin.jar" "${admin}"
admin_csrf=${csrf}
jq -n --rawfile b "${work}/export.b64" --arg e "${export_passphrase}" '{bundle: $b, exportPassphrase: $e}' > "${work}/import.json"
expect 200 "importing the export" request "${work}/admin.jar" -H 'Content-Type: application/json' -H "X-Kubehenge-CSRF: ${admin_csrf}" \
    --data-binary "@${work}/import.json" "${ui}/api/appliance/import"
setup_status
body=$(jq -c --arg p "${passphrase}" '{passphrase: $p, settings: .settings}' "${work}/body")
expect 202 "applying once after the import" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/setup" "${body}"
until_true 1800 "the apply after the import to end" job_ended
job_was apply succeeded true
# shellcheck disable=SC2016 # jq's variables, not the shell's.
body_has "the imported management cluster is not recorded as applied by ${new}" \
    --arg new "${new}" '(.upgrade.behind | not) and .upgrade.applied == $new'
management_credentials
until_true 600 "the interface to show ${cluster_name} with its worker again" workers_ready 1
what_runs > "${work}/running-after"
if ! diff "${work}/running-before" "${work}/running-after" >&2; then
    fail "the import replaced or restarted something (< before the export, > after the apply)"
fi

assistant_deletes_cluster

step "remove the template"
expect 200 "the templates" request "${work}/admin.jar" "${ui}/api/templates"
for vmid in $(jq -r '.templates[].vmid' "${work}/body"); do
    expect 204 "deleting template ${vmid}" delete "${work}/admin.jar" "${admin_csrf}" "${ui}/api/templates/${vmid}"
    until_true 600 "template ${vmid} to be gone" template_gone "${vmid}"
done

step "remove the management cluster from the interface"
body=$(jq -n --arg p "${passphrase}" '{passphrase: $p, confirm: "remove", removeBackups: true}')
expect 202 "the removal" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/setup/remove" "${body}"
until_true 3600 "the removal to end" job_ended
job_was remove succeeded false
pvesh get "/access/users/${admin}/token" --output-format json |
    jq -e 'any(.[]; .tokenid | startswith("kubehenge-mcp-")) | not' > /dev/null ||
    fail "the removal left an assistant's API token"

scan_journal "${ctid}"
scan_report "$(basename "$0" .sh)"

step "remove the appliance"
remove_appliance
delete_backups "${ctid}"

step "Proxmox VE as it was"
inventory > "${work}/after"
if ! diff "${work}/before" "${work}/after" >&2; then
    fail "Proxmox VE is not left as it was (< before the test, > after it)"
fi

printf '\nPASS\n'

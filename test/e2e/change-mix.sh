#!/bin/sh
# End-to-end test of what users change on a running cluster, on a Proxmox VE host, against a running
# management cluster. A cluster of one distribution starts without CIS hardening and takes three
# changes in turn, as a user makes them with the kubehenge command or kubectl: CIS hardening on, an
# add-on on, the firewall off, a worker pool scaled up or a second one added
# (test/e2e/ci/change-mix-draw.sh). The seed draws the distribution and the changes and their order,
# by default from the day, or from KUBEHENGE_E2E_CHANGE_SEED. Then each change that can be undone is
# undone, last first.
#
# Each change is waited for until the cluster is settled: the Cluster available, its machines running,
# its nodes ready and the interface's health healthy. The interface's health of the cluster is read
# every 15 seconds meanwhile. Then the test checks that
#   - no item of warning or error severity showed during the change that test/e2e/change-mix-allow.txt
#     does not allow,
#   - the health has none once settled, and
#   - no Warning event keeps firing after that.
# The logs and events of both clusters are scanned before the cluster is deleted (log-scan.sh).
#
#   test/e2e/change-mix.sh
#
# KUBECONFIG points at the management cluster. KUBEHENGE_PROXMOX_URL and KUBEHENGE_PROXMOX_TOKEN
# reach Proxmox VE with rights to inspect everything; KUBEHENGE_PROXMOX_CA is the API's CA if the
# system does not trust it. Network and storage, as for workload-cluster.sh: KUBEHENGE_E2E_BRIDGE,
# KUBEHENGE_E2E_PREFIX, KUBEHENGE_E2E_GATEWAY, KUBEHENGE_E2E_DNS, KUBEHENGE_E2E_STORAGE,
# KUBEHENGE_E2E_ADDRESSES, KUBEHENGE_E2E_ENDPOINT. KUBEHENGE_E2E_VERSION is the Kubernetes version
# of the cluster's distribution, and for Talos KUBEHENGE_E2E_TALOS_VERSION its Talos release.
# KUBEHENGE_E2E_CONTROL_PLANE_CORES (default 2) sizes the control plane. KUBEHENGE_E2E_NAMESPACE
# (default e2e-team) is a namespace the web interface manages, where the cluster is made with the
# interface's own account. KUBEHENGE_E2E_REGISTRY and KUBEHENGE_E2E_RELEASE_MIRROR are as in
# workload-cluster.sh.
set -eu

# shellcheck source=common.sh
. "$(dirname "$0")/common.sh"
# shellcheck source=log-scan.sh
. "$(dirname "$0")/log-scan.sh"
# shellcheck source=ci/change-mix-draw.sh
. "$(dirname "$0")/ci/change-mix-draw.sh"
# shellcheck source=ci/room.sh
. "$(dirname "$0")/ci/room.sh"

change_mix_seed
change_mix_draw "${mix_seed}"
distribution=${mix_distribution}
changes=${mix_changes}
printf 'change-mix: seed %s, %s, changes in order: %s\n' "${mix_seed}" "${distribution}" "${changes}"

: "${KUBECONFIG:?KUBECONFIG must point at the management cluster}"
: "${KUBEHENGE_PROXMOX_URL:?}" "${KUBEHENGE_PROXMOX_TOKEN:?}"
: "${KUBEHENGE_E2E_BRIDGE:?}" "${KUBEHENGE_E2E_PREFIX:?}" "${KUBEHENGE_E2E_GATEWAY:?}" "${KUBEHENGE_E2E_DNS:?}" "${KUBEHENGE_E2E_STORAGE:?}"
: "${KUBEHENGE_E2E_ADDRESSES:?}" "${KUBEHENGE_E2E_ENDPOINT:?}" "${KUBEHENGE_E2E_VERSION:?}"

work=$(mktemp -d)
suffix=$(head -c 4 /dev/urandom | od -An -tx1 | tr -d ' \n')
name=e2e-mix-${suffix}
ns=${KUBEHENGE_E2E_NAMESPACE:-e2e-team}
class=kubehenge-${distribution}
interface_pid=
make -s -C "$(dirname "$0")/../.." build > /dev/null
kubehenge="$(dirname "$0")/../../dist/kubehenge"
allow_file=${KUBEHENGE_E2E_CHANGE_MIX_ALLOW:-$(dirname "$0")/change-mix-allow.txt}

cleanup() {
    status=$?
    [ -z "${interface_pid}" ] || kill "${interface_pid}" 2> /dev/null || true
    if [ "${status}" -ne 0 ]; then
        printf '\nleaving cluster %s/%s for inspection; delete it with: kubectl -n %s annotate cluster %s kubehenge.dev/allow-deletion=true && kubectl -n %s delete cluster %s\n' "${ns}" "${name}" "${ns}" "${name}" "${ns}" "${name}"
    fi
    rm -rf "${work}"
}
trap cleanup EXIT

curl_ca=
[ -z "${KUBEHENGE_PROXMOX_CA:-}" ] || curl_ca="--cacert ${KUBEHENGE_PROXMOX_CA}"
# shellcheck disable=SC2086 # curl_ca is empty or one option and its argument.
pve() { curl -sS --fail ${curl_ca} -H "Authorization: PVEAPIToken=${KUBEHENGE_PROXMOX_TOKEN}" "$@"; }
pve_get() { pve "${KUBEHENGE_PROXMOX_URL}/api2/json/$1"; }
json_list() { printf '%s' "$1" | jq -R 'split(",")'; }
wl() { KUBECONFIG=${work}/workload kubectl --request-timeout=20s "$@"; }

step "a cluster of ${distribution} in ${ns}, as the interface creates one"
kubectl -n kubehenge-system get configmap kubehenge-interface -o jsonpath='{.data.namespaces}' |
    jq -e --arg n "${ns}" 'index($n) > 0' > /dev/null || fail "the interface is not given namespace ${ns}"
kubectl config view --raw --minify -o jsonpath='{.clusters[0].cluster.certificate-authority-data}' | base64 -d > "${work}/management-ca.crt"
management_server=$(kubectl config view --minify -o jsonpath='{.clusters[0].cluster.server}')
interface_token=$(kubectl -n kubehenge-system create token kubehenge-interface --duration=4h)
creator_config=${work}/interface.kubeconfig
kubectl --kubeconfig "${creator_config}" config set-cluster management --server="${management_server}" \
    --certificate-authority="${work}/management-ca.crt" --embed-certs > /dev/null
kubectl --kubeconfig "${creator_config}" config set-credentials interface --token="${interface_token}" > /dev/null
kubectl --kubeconfig "${creator_config}" config set-context interface --cluster=management --user=interface > /dev/null
kubectl --kubeconfig "${creator_config}" config use-context interface > /dev/null
creator() { kubectl --kubeconfig "${creator_config}" "$@"; }

class_json=$(kubectl -n kubehenge-system get clusterclass "${class}" -o json)
# The nodes are sized for the add-ons this run switches on, the cert-manager monitoring brings, and
# Rancher's agent, which every cluster starts with.
sized_for=$(printf '%s\n' "${changes}" | tr ' ' '\n' | sed -n 's/^addon-//p' |
    jq -Rsc 'split("\n") | map(select(. != "")) | . + (if index("monitoring") then ["certManager"] else [] end) + ["rancherAgent"]')
cni=
[ "${distribution}" != kubeadm ] || cni=cilium
worker_memory=$(worker_memory_for "${class_json}" "${sized_for}" false "${cni}")
worker_cores=$(printf '%s' "${class_json}" | jq -r --argjson on "${sized_for}" '
    (.metadata.annotations["kubehenge.dev/addon-cpu"] | fromjson) as $addon
    | (.metadata.annotations["kubehenge.dev/node-cpu"] | fromjson) as $node
    | [(.spec.variables[] | select(.name == "workerMachine") | .schema.openAPIV3Schema.properties.cores.minimum),
        (($node.worker + ($node.workers // 0) + ([$on[] | $addon[.]] | add)) / 1000 | ceil)]
    | max')
control_plane_need=$(printf '%s' "${class_json}" | jq -r --argjson on "${sized_for}" --arg cni "${cni}" '
    (.metadata.annotations["kubehenge.dev/addon-control-plane-memory"] // "{}" | fromjson) as $grows
    | (.metadata.annotations["kubehenge.dev/cni-control-plane-memory"] // "{}" | fromjson) as $cnis
    | (.metadata.annotations["kubehenge.dev/node-memory"] | fromjson) as $node
    | $node.controlPlane + ([$on[] | $grows[.] // 0] | add) + ($cnis[$cni] // 0)')
control_plane_memory=$(printf '%s' "${class_json}" | jq -r --argjson need "${control_plane_need}" '
    [(.metadata.annotations["kubehenge.dev/control-plane-sizes"] | fromjson | map(select(.workers <= 1)) | last | .memoryMiB),
        (.spec.variables[] | select(.name == "controlPlaneMachine") | .schema.openAPIV3Schema.properties.memoryMiB.minimum),
        $need]
    | max')
echo "workers with ${worker_memory} MiB of memory and ${worker_cores} cores, the control plane with ${control_plane_memory} MiB"
# The balloon floors, as workload-cluster.sh writes them, with those of pool-add's worker.
if [ -n "${KUBEHENGE_E2E_BALLOON_FILE:-}" ]; then
    worker_need=$(worker_need_for "${class_json}" "${sized_for}" false "${cni}")
    balloon_floor "${worker_need}" "${worker_memory}"
    worker_floor=${floor}
    balloon_floor "${control_plane_need}" "${control_plane_memory}"
    printf '%s-md-* %s\n%s-extra-* %s\n%s-* %s\n' "${name}" "${worker_floor}" "${name}" "${worker_floor}" "${name}" "${floor}" > "${KUBEHENGE_E2E_BALLOON_FILE}"
fi

cni_variable=
[ -z "${cni}" ] || cni_variable=$(printf '      - name: cni\n        value: %s\n' "${cni}")
talos_variable=
if [ "${distribution}" = talos ]; then
    talos_variable=$(printf '      - name: talosVersion\n        value: %s\n' "${KUBEHENGE_E2E_TALOS_VERSION:?the Talos release the cluster starts on}")
fi
own_registry=
if [ -n "${KUBEHENGE_E2E_REGISTRY:-}" ]; then
    own_registry=$(printf '      - name: registryMirrors\n        value: [{registry: ghcr.io, endpoints: ["http://%s"]}]\n' "${KUBEHENGE_E2E_REGISTRY}")
fi
release_mirror=$(release_mirror_variable)
addresses=$(json_list "${KUBEHENGE_E2E_ADDRESSES}")
dns_servers=$(json_list "${KUBEHENGE_E2E_DNS}")
cat > "${work}/cluster.yaml" << EOF
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: ${name}
  namespace: ${ns}
spec:
  topology:
    classRef:
      name: ${class}
      namespace: kubehenge-system
    version: ${KUBEHENGE_E2E_VERSION}
    controlPlane:
      replicas: 1
    workers:
      machineDeployments:
        - class: worker
          name: md-0
          replicas: 1
    variables:
      - name: controlPlaneEndpoint
        value: "${KUBEHENGE_E2E_ENDPOINT}"
      - name: network
        value:
          bridge: ${KUBEHENGE_E2E_BRIDGE}
          addresses: ${addresses}
          prefix: ${KUBEHENGE_E2E_PREFIX}
          gateway: ${KUBEHENGE_E2E_GATEWAY}
          dnsServers: ${dns_servers}
      - name: storage
        value: ${KUBEHENGE_E2E_STORAGE}
      - name: controlPlaneMachine
        value: {memoryMiB: ${control_plane_memory}, cores: ${KUBEHENGE_E2E_CONTROL_PLANE_CORES:-2}}
      - name: workerMachine
        value: {memoryMiB: ${worker_memory}, cores: ${worker_cores}}
${cni_variable}
${talos_variable}
${own_registry}
${release_mirror}
      - name: cis
        value: false
      # The test makes the changes itself. Automatic upgrades would start on their own schedule.
      - name: upgrades
        value: {mode: "off", nodeImages: false}
EOF
webhook_retried creator create -f "${work}/cluster.yaml"
available() { kubectl -n "${ns}" wait --for=condition=Available "cluster/${name}" --timeout=1s > /dev/null 2>&1; }
until_true 2400 "cluster ${name} available" available
kubectl -n "${ns}" get secret "${name}-kubeconfig" -o jsonpath='{.data.value}' | base64 -d > "${work}/workload"

step "the interface and kubehenge cluster, as a Proxmox VE API token"
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 -subj /CN=127.0.0.1 \
    -addext subjectAltName=IP:127.0.0.1 -keyout "${work}/interface.key" -out "${work}/interface.crt" 2> /dev/null
KUBECONFIG=${creator_config} "${kubehenge}" serve --listen 127.0.0.1:18443 \
    --tls-cert "${work}/interface.crt" --tls-key "${work}/interface.key" > "${work}/interface.log" 2>&1 &
interface_pid=$!
export KUBEHENGE_LOGIN_FILE="${work}/login.json"
logged_in() { "${kubehenge}" login https://127.0.0.1:18443 --ca "${work}/interface.crt" > /dev/null; }
until_true 60 "kubehenge login to the interface, with the token" logged_in
# -n goes last: only the commands that find one cluster by its name take it.
kh() { "${kubehenge}" cluster "$@" -n "${ns}"; }
api_token=$(jq -r .token "${KUBEHENGE_LOGIN_FILE}")
health_url=https://127.0.0.1:18443/api/clusters/${ns}/${name}/health
# sample: reads the cluster's health from the interface into ${work}/health.json. An answer that
# fails while nodes are replaced is no sample.
sample() {
    curl -sS --fail --cacert "${work}/interface.crt" -H "Authorization: PVEAPIToken=${api_token}" \
        "${health_url}" > "${work}/health.next" 2> /dev/null && jq -e 'type == "object"' "${work}/health.next" > /dev/null &&
        mv "${work}/health.next" "${work}/health.json"
}
# record <label>: what warning or error items and Warning events the last sample shows, one line
# each, with the label of the change that was running.
record() {
    jq -r --arg c "$1" '(.attention // [])[] | select(.severity == "warning" or .severity == "error")
        | [$c, .severity, .section, .what, ((.message // "") | gsub("[\t\n]"; " "))] | @tsv' "${work}/health.json" >> "${work}/seen-$1"
    jq -r --arg c "$1" '(.events.items // [])[] | select(.type == "Warning")
        | [$c, .reason, .object, (.message | gsub("[\t\n]"; " ")), (.count | tostring), .last] | @tsv' "${work}/health.json" >> "${work}/events-$1"
}
tab=$(printf '\t')
# The allow-list as change, section, pattern and reason with tabs between, as log-allow.txt is read.
awk -F '|' 'BEGIN { OFS = "\t" } function trim(s) { gsub(/^ +| +$/, "", s); return s }
    /^ *(#|$)/ { next }
    { p = $3; for (i = 4; i < NF; i++) p = p "|" $i; print trim($1), trim($2), trim(p), trim($NF) }' "${allow_file}" > "${work}/allow"
# allowed <change> <section> <text>: whether the allow-list names the item, with the reason in why.
allowed() {
    while IFS="${tab}" read -r allow_change allow_section allow_pattern allow_why; do
        # shellcheck disable=SC2254 # the change and section are globs.
        case "$1" in ${allow_change}) ;; *) continue ;; esac
        # shellcheck disable=SC2254
        case "$2" in ${allow_section}) ;; *) continue ;; esac
        if printf '%s\n' "$3" | grep -Eq -- "${allow_pattern}"; then
            why=${allow_why}
            return 0
        fi
    done < "${work}/allow"
    return 1
}

# settled: whether the cluster is settled, and in stage what it waits for.
stage=
settled() {
    stage="the interface's health"
    # shellcheck disable=SC2310 # polled; a failed sample is no answer.
    sample || return 1
    stage="the Cluster's conditions"
    kubectl -n "${ns}" get "cluster/${name}" -o json | jq -e '(.status.observedGeneration // 0) == .metadata.generation
        and ([.status.conditions[]? | select(.type == "Available") | .status] == ["True"])
        and ([.status.conditions[]? | select(.type == "TopologyReconciled") | .status] == ["True"])
        and ([.status.conditions[]? | select(.status == "True" and (.type | IN("RollingOut", "ScalingUp", "ScalingDown", "Remediating")))] | length == 0)' > /dev/null || return 1
    stage="the machines running"
    machines=$(kubectl -n "${ns}" get machines -l "cluster.x-k8s.io/cluster-name=${name}" -o json) || return 1
    printf '%s' "${machines}" | jq -e '(.items | length > 0) and all(.items[]; .metadata.deletionTimestamp == null and .status.phase == "Running")' > /dev/null || return 1
    stage="the nodes ready"
    count=$(printf '%s' "${machines}" | jq '.items | length')
    # shellcheck disable=SC2310 # polled.
    wl get nodes -o json | jq -e --argjson n "${count}" '(.items | length) == $n and all(.items[]; any(.status.conditions[]; .type == "Ready" and .status == "True"))' > /dev/null || return 1
    verdict=$(jq -r .verdict "${work}/health.json")
    items=$(jq -r '[(.attention // [])[] | select(.what != "etcd disk slow") | .what] | join(", ")' "${work}/health.json")
    stage="the health, which is ${verdict}${items:+: ${items}}"
    [ "${verdict}" = healthy ] || { [ "${verdict}" = degraded ] && [ -z "${items}" ]; }
}

# settle <label> <seconds>: reads the health every 15 seconds until the cluster is settled, and fails
# at the limit. The first answer comes 45 seconds after the change, which the controllers need to
# notice it.
settle() {
    settle_label=$1
    settle_start=$(date +%s)
    settle_limit=$((settle_start + $2))
    : > "${work}/seen-${settle_label}"
    : > "${work}/events-${settle_label}"
    stage="the controllers to notice the change"
    while :; do
        # shellcheck disable=SC2310 # a failed sample is no record.
        if sample; then record "${settle_label}"; fi
        settle_now=$(date +%s)
        # shellcheck disable=SC2310 # polled.
        if [ $((settle_now - settle_start)) -ge 45 ] && settled; then break; fi
        [ "${settle_now}" -lt "${settle_limit}" ] || fail "timed out: ${settle_label} not settled in $2 s; waiting for ${stage}"
        printf '  %s: waiting for %s, %d s left\n' "${settle_label}" "${stage}" $((settle_limit - settle_now))
        sleep 15
    done
}

# warnings_clear: whether the last sample shows no item of warning or error severity but a slow etcd disk.
warnings_clear() {
    # shellcheck disable=SC2310 # polled; a failed sample is no answer.
    sample || return 1
    record "${settle_label}"
    items=$(jq -r '(.attention // [])[] | select((.severity == "warning" or .severity == "error") and .what != "etcd disk slow") | "\(.severity) \(.what): \(.message // "")"' "${work}/health.json")
    [ -z "${items}" ]
}
# warning_times: the Warning events of the last sample, as {k: reason, object and message, t: when it last
# happened}. A count can grow after the fact, when the reporter flushes an event series late.
warning_times() {
    jq -c '[(.events.items // [])[] | select(.type == "Warning") | {k: "\(.reason) on \(.object): \(.message)", t: (.last | sub("\\.[0-9]+"; "") | fromdate)}]' "${work}/health.json"
}

# judge_seen <label>: fails on a recorded item the allow-list does not name, and starts the record afresh.
judge_seen() {
    sort -u "${work}/seen-$1" > "${work}/seen-$1.sorted"
    unallowed=
    while IFS="${tab}" read -r seen_change seen_severity seen_section seen_what seen_message; do
        why=
        # shellcheck disable=SC2310 # the answer is the item's.
        if allowed "${seen_change}" "${seen_section}" "${seen_what}: ${seen_message}"; then
            printf 'allowed (%s): %s %s: %s\n' "${why}" "${seen_severity}" "${seen_what}" "${seen_message}"
        else
            unallowed="${unallowed}
  ${seen_severity} in ${seen_section}: ${seen_what}: ${seen_message}"
        fi
    done < "${work}/seen-$1.sorted"
    [ -z "${unallowed}" ] || fail "while ${1} ran, the health showed${unallowed}"
    : > "${work}/seen-$1"
}

# check <label>: the checks of a settled change.
check() {
    step "${1} settled: what the health showed while it ran"
    judge_seen "$1"
    step "${1} settled: the health holds no warning or error"
    until_true 300 "no warning or error in the health" warnings_clear
    step "${1} settled: no Warning event keeps firing"
    before=$(warning_times)
    calm_from=$(date +%s)
    sleep 90
    # shellcheck disable=SC2310 # polled; a failed sample is no answer.
    sample || fail "the interface gave no health to look for events in"
    record "${1}"
    after=$(warning_times)
    again=$(jq -nr --argjson a "${before}" --argjson b "${after}" --argjson from "${calm_from}" \
        '[$b[] | . as $e | ([$from, ($a[] | select(.k == $e.k) | .t)] | max) as $was | select($e.t > $was) | "\($e.k)\t\($e.t | todate)"] | unique | .[]')
    fired=
    while IFS="${tab}" read -r again_event again_at; do
        [ -n "${again_event}" ] || continue
        why=
        # shellcheck disable=SC2310 # the answer is the event's.
        if allowed "${1}" events "${again_event}"; then
            printf 'allowed (%s): %s\n' "${why}" "${again_event}"
        else
            fired="${fired:+${fired}; }${again_event} (at ${again_at})"
        fi
    done << EOF
${again}
EOF
    [ -z "${fired}" ] || fail "after ${1} settled, these Warning events fired again: ${fired}"
    step "${1} settled: what the health showed since"
    judge_seen "$1"
}

# apply <change>, undo <change>: the change as a user makes it, and its reverse.
apply() {
    case $1 in
        cis-on) kh update "${name}" --cis ;;
        addon-headlamp) kh addon enable "${name}" headlamp ;;
        addon-monitoring) kh addon enable "${name}" monitoring ;;
        firewall-off) set_variable "${name}" firewall '{"enabled":false}' ;;
        workers-up) kh scale "${name}" --workers md-0=2 ;;
        pool-add) kh pool set "${name}" extra --workers 1 ;;
        *) fail "no change $1" ;;
    esac
}
undo() {
    case $1 in
        addon-headlamp) kh addon disable "${name}" headlamp ;;
        addon-monitoring) kh addon disable "${name}" monitoring ;;
        firewall-off) set_variable "${name}" firewall '{"enabled":true}' ;;
        workers-up) kh scale "${name}" --workers md-0=1 ;;
        pool-add) kh pool delete "${name}" extra --yes ;;
        *) fail "no reverse of $1" ;;
    esac
}

step "the cluster settles"
settle start 1800
check start

undone=
for change in ${changes}; do
    step "change ${change}"
    apply "${change}"
    limit=$(change_mix_timeout "${change}")
    settle "${change}" "${limit}"
    check "${change}"
    # Undoing CIS hardening would replace every node again.
    [ "${change}" = cis-on ] || undone="${change} ${undone}"
done
for change in ${undone}; do
    step "reverse of ${change}"
    undo "${change}"
    limit=$(change_mix_timeout "${change}")
    settle "${change}-undo" "${limit}"
    check "${change}-undo"
done

step "the logs and events of both clusters hold nothing a healthy run does not"
scan_get_management() { kubectl get --raw "$1"; }
scan_get_workload() { wl get --raw "$1"; }
scan_cluster management scan_get_management
scan_cluster workload scan_get_workload
scan_text interface "${work}/interface.log"
scan_report "$(basename "$0" .sh)"

step "delete the cluster"
creds=$(kubectl -n "${ns}" get secret "${name}.proxmox-token" -o json | jq -c '.data | map_values(@base64d)')
owner=$(printf '%s' "${creds}" | jq -r .volumeOwner)
webhook_retried creator -n "${ns}" annotate "cluster/${name}" kubehenge.dev/allow-deletion=true > /dev/null
webhook_retried creator -n "${ns}" delete "cluster/${name}" --wait=false
kubectl -n "${ns}" wait --for=delete "cluster/${name}" --timeout=30m
# A failed request is not an empty list.
# shellcheck disable=SC2310 # polled; a failed request leaves the pool counted as there.
pool_removed() { pools=$(pve_get pools) && ! printf '%s' "${pools}" | jq -e --arg n "${ns}.${name}" '.data[] | select(.poolid | endswith("/" + $n))' > /dev/null; }
until_true 300 "the cluster's pool removed" pool_removed
vms=$(pve_get "cluster/resources?type=vm")
printf '%s' "${vms}" | jq -e --argjson o "${owner}" --arg n "${name}" '[.data[] | select(.vmid == $o or (.name // "" | startswith($n + "-")))] | length == 0' > /dev/null ||
    fail "VMs of the cluster are still there"

printf '\nPASS\n'

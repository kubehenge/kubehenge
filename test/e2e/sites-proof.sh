#!/bin/sh
# shellcheck disable=SC2310,SC2311 # a proof's failure is its result, not the script's end
# shellcheck disable=SC2016 # jq programs
set -eu

work=$(readlink -f "${1:?usage: $0 <work directory> [phase]}")
phase=${2:-all}
script=$(readlink -f "$0")
repo=$(readlink -f "$(dirname "${script}")/../..")
: "${KUBEHENGE_PROXMOX_URL:?}" "${KUBEHENGE_PROXMOX_TOKEN:?}" "${KUBEHENGE_PROXMOX_CA:?}" "${KUBEHENGE_E2E_REGISTRY:?}"
# shellcheck source=common.sh
. "${repo}/test/e2e/common.sh"
# shellcheck source=ci/templates.sh
. "${repo}/test/e2e/ci/templates.sh"
kubernetes_versions "${repo}"
export KUBECONFIG="${work}/kubeconfig.yaml"
results=${work}/sites-proof.txt
state=${work}/sites
ns=e2e-sites
tofu=${TOFU:-tofu}
mkdir -p "${state}"
# The runner's Go may be older than go.mod's, and the workflow forbids it to fetch another.
export GOTOOLCHAIN=auto

result() { printf 'PROOF %s: %s = %s\n' "$1" "$2" "$3" | tee -a "${results}"; }
now() { date +%s; }

pve1() { docker exec kubehenge-e2e-pve "$@"; }
pve2() { docker exec kubehenge-e2e-pve2 "$@"; }
on() {
    on_node=$1
    shift
    if [ "${on_node}" = two ]; then pve2 "$@"; else pve1 "$@"; fi
}
vms() {
    on "$1" pvesh get /cluster/resources --type vm --output-format json |
        jq -r '.[] | select((.template // 0) == 0) | "\(.vmid) \(.name) \(.status)"' | sort
}
qm_tasks() {
    on "$1" pvesh get /nodes/pve/tasks --since "$2" --limit 2000 --output-format json |
        jq -r '.[] | select(.type == ("qmclone", "qmdestroy", "qmstart", "qmstop", "qmcreate", "qmreboot", "qmshutdown")) | "\(.type) \(.id)"' | sort
}
k() { kubectl -n "${ns}" "$@"; }
machines() {
    k get proxmoxmachines -l "cluster.x-k8s.io/cluster-name=$1" -o json |
        jq -r '.items[] | "\(.metadata.name) \(.spec.virtualMachineID // "none")"' | sort
}
one_line() { tr '\n' ';' | head -c 600; }

apply_module() {
    cp "$1/test/e2e/ci/main.tf" "$1/management-cluster/.terraform.lock.hcl" "${work}/mgmt/"
    sed -i "$2" "${work}/mgmt/main.tf"
    TF_VAR_repository=$1 TF_CLI_CONFIG_FILE=$1/dist/cache/providers/tofu.tfrc \
        "${tofu}" -chdir="${work}/mgmt" init -input=false -lockfile=readonly -upgrade=false > /dev/null
    TF_VAR_repository=$1 TF_CLI_CONFIG_FILE=$1/dist/cache/providers/tofu.tfrc \
        "${tofu}" -chdir="${work}/mgmt" apply -input=false -auto-approve
    "${tofu}" -chdir="${work}/mgmt" output -raw kubeconfig > "${KUBECONFIG}"
}

# make_template <node> <repository whose binary makes it> <options...>
make_template() {
    template_node=$1 template_repo=$2
    shift 2
    if [ "${template_node}" = two ]; then
        KUBEHENGE_PROXMOX_URL=https://172.21.99.4:8006 KUBEHENGE_PROXMOX_CA=${state}/two-ca.pem \
            KUBEHENGE_PROXMOX_TOKEN=$(cat "${state}/two-token") \
            SSL_CERT_FILE=${state}/two-bundle.pem \
            "${template_repo}/dist/kubehenge" template create "$@" --cpu-type host --node pve --storage local
    else
        "${template_repo}/dist/kubehenge" template create "$@" --cpu-type host --node pve --storage local
    fi
}

class_json() { kubectl -n kubehenge-system get clusterclass "kubehenge-$1" -o json; }
class_offers() {
    class_json "$1" | jq -e '.metadata.annotations | (.["kubehenge.dev/node-os-templates"] // .["kubehenge.dev/talos-templates"] // .["kubehenge.dev/kubeadm-versions"] // "") | length > 2' > /dev/null
}
minimum() {
    class_json "$1" | jq -r --arg v "$2" '.spec.variables[] | select(.name == $v) | .schema.openAPIV3Schema.properties.memoryMiB.minimum'
}

# cluster <name> <type> <version> <subnet third octet> <first host> <location> <extra variables>
cluster() {
    c_name=$1 c_type=$2 c_version=$3 c_net=172.20.$4 c_first=$5 c_location=$6
    c_cp=$(minimum "${c_type}" controlPlaneMachine)
    [ "${c_cp}" -ge 2048 ] || c_cp=2048
    c_worker=$(minimum "${c_type}" workerMachine)
    [ "${c_worker}" -ge 1536 ] || c_worker=1536
    cat > "${state}/${c_name}.yaml" << EOF
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: ${c_name}
  namespace: ${ns}
  annotations:
    kubehenge.dev/location: "${c_location}"
spec:
  topology:
    classRef:
      name: kubehenge-${c_type}
      namespace: kubehenge-system
    version: ${c_version}
    controlPlane:
      replicas: 1
    workers:
      machineDeployments:
        - class: worker
          name: md-0
          replicas: 1
    variables:
      - name: registryMirrors
        value: [{registry: ghcr.io, endpoints: ["http://${KUBEHENGE_E2E_REGISTRY}"]}]
      - name: controlPlaneEndpoint
        value: "${c_net}.${c_first}"
      - name: network
        value:
          bridge: vmbr0
          addresses: ["${c_net}.$((c_first + 1))-${c_net}.$((c_first + 7))"]
          prefix: 24
          gateway: ${c_net}.1
          dnsServers: ["${c_net}.1"]
      - name: storage
        value: local
      - name: controlPlaneMachine
        value: {memoryMiB: ${c_cp}, cores: 2}
      - name: workerMachine
        value: {memoryMiB: ${c_worker}, cores: 2}
      - name: upgrades
        value: {mode: "off", nodeImages: false}
$7
EOF
    webhook_retried kubectl apply -f "${state}/${c_name}.yaml"
}
available() { k wait --for=condition=Available "cluster/$1" --timeout="$2" > /dev/null; }
set_replicas() {
    webhook_retried k patch "cluster/$1" --type=json \
        -p "[{\"op\":\"replace\",\"path\":\"/spec/topology/workers/machineDeployments/0/replicas\",\"value\":$2}]"
}
workers_are() {
    seen=$(k get machinedeployments -l "cluster.x-k8s.io/cluster-name=$1" -o json |
        jq -c '.items[0].status | {replicas, readyReplicas}')
    printf '%s' "${seen}" | jq -e --argjson n "$2" '(.replicas // 0) == $n and (.readyReplicas // 0) == $n' > /dev/null
}
scale() {
    set_replicas "$1" "$2"
    until_true 900 "$1 at $2 workers" workers_are "$1" "$2"
}
delete_cluster() {
    k annotate "cluster/$1" kubehenge.dev/allow-deletion=true
    k delete "cluster/$1" --timeout=12m
}
names_on() { vms "$1" | awk -v p="$2-" 'index($2, p) == 1 { print $1 ":" $2 }'; }

start_second() {
    mkdir -p "${work}/vz2"
    sed -e 's/172\.20\.99\./172.20.98./g' -e 's/fd99:20:99::/fd99:20:98::/' -e 's/02:00:ac:14:63:01/02:00:ac:14:62:01/' \
        "${repo}/test/e2e/pve/interfaces" > "${state}/interfaces2"
    docker run -d --name kubehenge-e2e-pve2 --hostname pve --privileged --cgroupns=private \
        --network kubehenge-e2e --ip 172.21.99.4 --tmpfs /run --tmpfs /run/lock --shm-size 1g \
        -v "${state}/interfaces2:/etc/network/interfaces" \
        -v /sys/kernel/security:/sys/kernel/security -v "${work}/vz2:/var/lib/vz" kubehenge-e2e-pve > /dev/null
    until_true 600 "the second Proxmox VE" second_answers
    pve2 pvesh set /nodes/pve/firewall/options --nftables 1 --enable 0
    until_true 300 "the second Proxmox VE reaching itself over SSH" pve2 ssh -e none \
        -o UserKnownHostsFile=/etc/pve/nodes/pve/ssh_known_hosts -o GlobalKnownHostsFile=none \
        -o BatchMode=yes -o HostKeyAlias=pve root@172.21.99.4 true
    pve2 pvesm set local --content iso,vztmpl,backup,images,snippets,import,rootdir
    pve2 pvesm add dir own --path /var/lib/vz/own --mkdir 1 --content images
    pve2 cat /etc/pve/pve-root-ca.pem > "${state}/two-ca.pem"
    cat "${SSL_CERT_FILE:?}" "${state}/two-ca.pem" > "${state}/two-bundle.pem"
    (
        umask 077
        secret=$(pve2 pveum user token add root@pam e2e --privsep 0 --output-format json | jq -r .value)
        printf 'root@pam!e2e=%s' "${secret}" > "${state}/two-token"
    )
    sudo ip route replace 172.20.98.0/24 via 172.21.99.4
    pve1 ip route replace 172.20.98.0/24 via 172.21.99.4
}
second_answers() { pve2 systemctl is-active --quiet pveproxy.service && pve2 pvesh get /version > /dev/null 2>&1; }

publish_second() {
    token=$(cat "${state}/two-token")
    (
        umask 077
        jq -n --arg url https://172.21.99.4:8006 --rawfile ca "${state}/two-ca.pem" --arg id "${token%%=*}" --arg secret "${token#*=}" \
            '{stringData: {"second.url": $url, "second.ca": $ca, "second.token": $id, "second.secret": $secret}}' > "${state}/patch.json"
    )
    kubectl -n proxmox-infrastructure-system patch secret kubehenge-locations --type=merge --patch-file "${state}/patch.json" > /dev/null
    rm "${state}/patch.json"
    # The kubelet takes up to two minutes to show a Secret's new keys in a mounted volume.
    sleep 150
}

# The controller makes a cluster's pools on the first Proxmox VE only.
pool_on_second() {
    workload=$("${tofu}" -chdir="${work}/mgmt" output -json proxmox_objects | jq -r .workload_pool)
    pve2 pvesh create /pools --poolid "${workload}" > /dev/null 2>&1 || true
    pve2 pvesh create /pools --poolid "${workload}/${ns}.$1"
}

cut_second() {
    pve2 iptables-nft -I INPUT -i eth0 -j DROP
    pve2 iptables-nft -I FORWARD -i eth0 -j DROP
}
cut_api() { pve2 iptables-nft -I INPUT -i eth0 -p tcp --dport 8006 -j DROP; }
slow_second() { pve2 tc qdisc add dev eth0 root netem delay 2s; }
restore_second() {
    while pve2 iptables-nft -D INPUT -i eth0 -j DROP 2> /dev/null; do :; done
    while pve2 iptables-nft -D FORWARD -i eth0 -j DROP 2> /dev/null; do :; done
    while pve2 iptables-nft -D INPUT -i eth0 -p tcp --dport 8006 -j DROP 2> /dev/null; do :; done
    pve2 tc qdisc del dev eth0 root 2> /dev/null || true
}
relay_log() {
    kubectl -n proxmox-infrastructure-system logs -l cluster.x-k8s.io/provider=infrastructure-proxmox \
        -c kubehenge-location-relay --tail=-1 > "${work}/relay.log" 2>&1 || true
}

make_one() {
    cluster sites-one k3s "${K3S_VERSION}" 99 20 local '      - name: cni
        value: flannel'
}
make_two() {
    pool_on_second sites-two
    cluster sites-two k3s "${K3S_VERSION}" 98 20 second '      - name: cni
        value: flannel'
}
# Each proof runs alone: it makes whatever an earlier one did not.
ensure_cluster() {
    k get "cluster/sites-$1" > /dev/null 2>&1 || "make_$1"
    available "sites-$1" 20m
}

proof1() {
    started=$(now)
    make_one
    available sites-one 20m
    foreign=$(qm_tasks two "${started}" | one_line)
    result 1 "create on the first" "ok, on the first: $(names_on one sites-one | one_line) on the second: $(names_on two sites-one | one_line) qm tasks on the second meanwhile: ${foreign:-none}"
    started=$(now)
    make_two
    available sites-two 20m
    foreign=$(qm_tasks one "${started}" | one_line)
    result 1 "create on the second" "ok, on the second: $(names_on two sites-two | one_line) on the first: $(names_on one sites-two | one_line) qm tasks on the first meanwhile: ${foreign:-none}"
    for side in one two; do
        other=two
        [ "${side}" = one ] || other=one
        started=$(now)
        before=$(vms "${other}")
        scale "sites-${side}" 2
        scale "sites-${side}" 1
        after=$(vms "${other}")
        same=unchanged
        [ "${before}" = "${after}" ] || same="CHANGED"
        foreign=$(qm_tasks "${other}" "${started}" | one_line)
        result 1 "scale sites-${side} up and down" "ok, the other's VMs ${same}, its qm tasks meanwhile: ${foreign:-none}"
    done
}

delete_proof() {
    other=two
    [ "$1" = one ] || other=one
    started=$(now)
    before=$(vms "${other}")
    delete_cluster "sites-$1"
    left=$(names_on "$1" "sites-$1" | one_line)
    after=$(vms "${other}")
    same=unchanged
    [ "${before}" = "${after}" ] || same="CHANGED"
    foreign=$(qm_tasks "${other}" "${started}" | one_line)
    result 1 "delete sites-$1" "VMs left: ${left:-none}, the other's VMs ${same}, its qm tasks meanwhile: ${foreign:-none}"
}

one_has_vms() {
    seen=$(names_on one sites-one | wc -l)
    [ "${seen}" -ge "$1" ]
}
measure() {
    t0=$(now)
    set_replicas sites-one 2 > /dev/null
    until_true 900 "the new worker's VM" one_has_vms 3
    t_vm=$(($(now) - t0))
    until_true 900 "sites-one at 2 workers" workers_are sites-one 2
    t_ready=$(($(now) - t0))
    result 3 "scale on the first, second $1" "VM after ${t_vm} s, ready after ${t_ready} s"
    scale sites-one 1
}
proof3() {
    ensure_cluster one
    ensure_cluster two
    measure normal
    cut_second
    set_replicas sites-two 2
    sleep 60
    measure dead
    restore_second
    until_true 900 "sites-two at 2 workers after the cut" workers_are sites-two 2
    sudo modprobe sch_netem || sudo apt-get install -qy "linux-modules-extra-$(uname -r)" > /dev/null
    slow_second
    set_replicas sites-two 1
    sleep 60
    measure "answering 2 s late"
    restore_second
    until_true 900 "sites-two at 1 worker after the delay" workers_are sites-two 1
}

control_planes_are() {
    seen=$(k get kthreescontrolplanes -l cluster.x-k8s.io/cluster-name=sites-two -o json |
        jq -c '.items[0].status | {replicas, readyReplicas}')
    printf '%s' "${seen}" | jq -e --argjson n "$1" '(.replicas // 0) == $n and (.readyReplicas // 0) == $n' > /dev/null
}
watch_cut() {
    end=$(($(now) + $1))
    while [ "$(now)" -lt "${end}" ]; do
        printf '%s %s\n' "$(date -u +%T)" "$(machines sites-two | one_line)" | tee -a "${state}/cut-machines.txt"
        k get machines -l cluster.x-k8s.io/cluster-name=sites-two -o json |
            jq -r '.items[] | .metadata.name as $n | .status.conditions[]? | select(.type == ("HealthCheckSucceeded", "OwnerRemediated") and .status != "True") | "\($n) \(.type)=\(.status) \(.reason)"'
        sleep 60
    done
}
unchanged_since() {
    now_machines=$(machines sites-two)
    replaced=$(qm_tasks two "$3" | grep -E 'qm(clone|destroy|create)' | one_line || true)
    if [ "${now_machines}" = "$2" ] && [ -z "${replaced}" ]; then
        result 4 "$1" "nothing replaced: $(printf '%s' "$2" | one_line)"
    else
        result 4 "$1" "CHANGED: before $(printf '%s' "$2" | one_line) now $(printf '%s' "${now_machines}" | one_line) qm tasks: ${replaced:-none}"
    fi
}
two() { kubectl --kubeconfig "${state}/two.kubeconfig" "$@"; }
apply_step() {
    step_name=$1
    shift
    if ! said=$("$@" 2>&1); then
        result 4 "${step_name}" "could not run: $(printf '%s' "${said}" | one_line)"
        exit 1
    fi
    printf '%s\n' "${said}"
}
# Another location has no cloud controller, so the taint a node joins with is never lifted and
# etcd-proxy, which the k3s provider reads etcd through before it scales, is never scheduled.
untaint() {
    while :; do
        two taint nodes --all node.cloudprovider.kubernetes.io/uninitialized- > /dev/null 2>&1 || true
        sleep 15
    done
}
etcd_proxies_are() {
    seen=$(two -n kube-system get daemonset etcd-proxy -o jsonpath='{.status.numberReady}' 2>&1) && [ "${seen}" = "$1" ]
}
stuck() {
    two get nodes -o json | jq -r '.items[] | "\(.metadata.name) taints \([.spec.taints[]?.key] | join(","))"' || true
    two -n kube-system describe daemonset etcd-proxy || true
    two -n kube-system describe pods -l app=etcd-proxy || true
    why=$(k get kthreescontrolplanes -l cluster.x-k8s.io/cluster-name=sites-two -o json |
        jq -r '.items[0].status.conditions[]? | select(.status != "True" and .message != "") | "\(.type): \(.message)"')
    printf '%s\n' "${why}"
    result 4 "$1" "could not run: $(printf '%s' "${why:-etcd-proxy ready: ${seen}}" | one_line)"
    exit 1
}
proof4() {
    ensure_cluster two
    (
        umask 077
        k get secret sites-two-kubeconfig -o jsonpath='{.data.value}' | base64 -d > "${state}/two.kubeconfig"
    )
    result 4 "node taints on the second, lifted by hand from here" "$(two get nodes -o json |
        jq -r '.items[] | "\(.metadata.name): \([.spec.taints[]?.key] | join(","))"' | one_line)"
    untaint &
    untaint_pid=$!
    trap 'kill "${untaint_pid}" 2> /dev/null || true' EXIT
    (until_true 600 "a ready etcd-proxy on the second" etcd_proxies_are 1) || stuck "etcd-proxy before the scale-up"
    apply_step "three control planes" webhook_retried k patch cluster/sites-two --type=json \
        -p '[{"op":"replace","path":"/spec/topology/controlPlane/replicas","value":3}]'
    (until_true 900 "three control planes on the second" control_planes_are 3) || stuck "three control planes"
    (until_true 300 "three ready etcd-proxies on the second" etcd_proxies_are 3) || stuck "three etcd members"
    checks='{"checks":{"nodeStartupTimeoutSeconds":600,"unhealthyNodeConditions":[{"type":"Ready","status":"Unknown","timeoutSeconds":90},{"type":"Ready","status":"False","timeoutSeconds":90}]}}'
    apply_step "the health timeouts" webhook_retried k patch cluster/sites-two --type=json \
        -p "[{\"op\":\"add\",\"path\":\"/spec/topology/controlPlane/healthCheck\",\"value\":${checks}},{\"op\":\"add\",\"path\":\"/spec/topology/workers/machineDeployments/0/healthCheck\",\"value\":${checks}}]"
    sleep 120
    before=$(machines sites-two)
    started=$(now)
    apply_step "the full cut" cut_second
    watch_cut 600
    unchanged_since "during a 600 s full cut, 3 control planes, health timeouts 90 s" "${before}" "${started}"
    restore_second
    watch_cut 300
    unchanged_since "300 s after the full cut" "${before}" "${started}"
    apply_step "the port 8006 cut" cut_api
    watch_cut 480
    unchanged_since "during 480 s with port 8006 cut" "${before}" "${started}"
    restore_second
    watch_cut 300
    unchanged_since "300 s after the port cut" "${before}" "${started}"
    ready=yes
    available sites-two 5m && control_planes_are 3 || ready=no
    result 4 "sites-two available with 3 control planes afterwards" "${ready}"
}

proof5_start() {
    [ -x "${repo}/dist/kubehenge" ] || make -s -C "${repo}" build
    mkdir -p "${state}/relay"
    timeout -k 30 900 sh "${repo}/test/sitesrelay/run.sh" "${repo}/dist/kubehenge" "${state}/relay" > "${work}/sitesrelay.log" 2>&1 &
    proof5_pid=$!
}
proof5_end() {
    status=0
    wait "${proof5_pid}" || status=$?
    line=$(grep -o 'SITES-PROOF5 .*' "${work}/sitesrelay.log" | tail -n 1 || true)
    bad=$(grep ': read as ' "${work}/sitesrelay.log" | sed 's/^ *relay_test.go:[0-9]*: //' | tr '\n' ';' || true)
    result 5 "every capmox call against a failing upstream" "${line:-could not run: $(tail -n 5 "${work}/sitesrelay.log" | one_line)} (exit ${status}) ${bad}"
}

bounded() {
    number=$1 seconds=$2 name=$3
    status=0
    timeout -k 30 "${seconds}" sh "${script}" "${work}" "${name}" || status=$?
    restore_second || true
    relay_log
    [ "${status}" = 0 ] || result "${number}" "${name}" "not concluded (exit ${status}, 124 is the ${seconds} s limit)"
}

two_sites() {
    step "the management cluster, and a second Proxmox VE of its own"
    TF_VAR_capmox_own_sign_in=false
    export TF_VAR_capmox_own_sign_in
    apply_module "${repo}" ''
    start_second
    pve2 pvesh create /pools --poolid kubehenge-templates
    make_template one "${repo}" k3s > "${work}/template-one.log" 2>&1 &
    first_template=$!
    make_template two "${repo}" k3s > "${work}/template-two.log" 2>&1 || {
        cat "${work}/template-two.log" >&2
        exit 1
    }
    wait "${first_template}" || {
        cat "${work}/template-one.log" >&2
        exit 1
    }
    until_true 300 "the k3s class offering its template" class_offers k3s
    new_namespace kubectl "${ns}"
    publish_second
}

outage() {
    [ -x "${repo}/dist/kubehenge" ] || make -s -C "${repo}" build
    two_sites
    step "proof 4"
    bounded 4 5400 proof4
}

sites() {
    proof5_start
    two_sites
    step "proof 1"
    bounded 1 2700 proof1
    step "proof 3"
    bounded 3 1500 proof3
    step "proof 1, the first cluster's deletion"
    export DELETE=one
    bounded 1 900 delete
    step "proof 4"
    bounded 4 5400 proof4
    step "proof 1, the second cluster's deletion"
    export DELETE=two
    bounded 1 900 delete
    proof5_end
}

upgrade_version() {
    case "$1" in
        kubeadm | talos) echo "${from}" ;;
        *)
            awk -v minor="${from%.*}." -v build="+$1" 'index($1, minor) == 1 && index($1, build) { print $1 }' \
                "$2/pkg/provisioner/releasepins.txt" | sort -V | tail -n 1
            ;;
    esac
}
worker_of() {
    k get machines -l "cluster.x-k8s.io/cluster-name=$1,cluster.x-k8s.io/deployment-name" -o json |
        jq -r '.items[] | select(.status.phase == "Running") | .metadata.name'
}
worker_replaced() {
    seen=$(worker_of "$1")
    [ -n "${seen}" ] && [ "${seen}" != "$2" ]
}
# Scaling to no worker is refused for control planes of this size, so the worker's Machine goes
# instead, undrained, and its set makes another.
replace_worker() {
    old=$(worker_of "$1")
    [ -n "${old}" ] &&
        k annotate machine "${old}" machine.cluster.x-k8s.io/exclude-node-draining= &&
        k delete machine "${old}" --timeout=12m &&
        until_true 900 "$1 with a new worker" worker_replaced "$1" "${old}"
}
all_referenced() {
    seen=$(kubectl get proxmoxclusters -A -o json |
        jq -r '.items[] | "\(.metadata.namespace) \(.spec.credentialsRef.name // "none")"')
    printf '%s\n' "${seen}" | while read -r r_ns r_name; do
        kubectl -n "${r_ns}" get secret "${r_name}" > /dev/null 2>&1 || exit 1
    done
}
compare() {
    for type in ${KUBEHENGE_E2E_SITES_UPGRADE}; do
        after=$(machines "upg-${type}")
        before=$(cat "${state}/${type}.machines")
        if [ "${after}" = "${before}" ]; then
            result 2 "${type}, $1" "no machine replaced: $(printf '%s' "${after}" | one_line)"
        else
            result 2 "${type}, $1" "REPLACED: before $(printf '%s' "${before}" | one_line) after $(printf '%s' "${after}" | one_line)"
        fi
    done
}
proof2() {
    release=${work}/release
    first=20
    # The two clusters are more than the runner holds, so their balloons may give memory back
    # (ci/guests.sh), workers first in each pair since the first pattern that matches counts.
    floors=${RUNNER_TEMP:-/tmp}/balloon.txt
    : > "${floors}"
    for type in ${KUBEHENGE_E2E_SITES_UPGRADE}; do
        case "${type}" in
            kubeadm) printf 'upg-kubeadm-md-* 1536\nupg-kubeadm-* 3776\n' >> "${floors}" ;;
            rke2) printf 'upg-rke2-md-* 2048\nupg-rke2-* 3520\n' >> "${floors}" ;;
            k3s) printf 'upg-k3s-md-* 1536\nupg-k3s-* 2432\n' >> "${floors}" ;;
            *) printf 'upg-talos-md-* 1536\nupg-talos-* 2800\n' >> "${floors}" ;;
        esac
        extra=
        options=${type}
        case "${type}" in
            kubeadm)
                options="kubeadm --kubernetes-version ${from}"
                # Of the CNIs the class requires one of, Cilium takes the least control plane memory.
                extra=$(printf '      - name: cni\n        value: cilium')
                ;;
            talos)
                talos=$(sed -n 's/^\(const \)\{0,1\}[[:space:]]*DefaultTalosVersion = "\(v[^"]*\)".*/\2/p' "${release}/pkg/templates/plan.go")
                options="talos --talos-version ${talos}"
                extra=$(printf '      - name: talosVersion\n        value: %s' "${talos}")
                ;;
            *) ;;
        esac
        # shellcheck disable=SC2086 # one option or argument per word
        make_template one "${release}" ${options}
        until_true 300 "the ${type} class offering its template" class_offers "${type}"
        cluster "upg-${type}" "${type}" "$(upgrade_version "${type}" "${release}")" 99 "${first}" local "${extra}"
        first=$((first + 10))
    done
    for type in ${KUBEHENGE_E2E_SITES_UPGRADE}; do
        available "upg-${type}" 25m
    done
    sleep 180
    for type in ${KUBEHENGE_E2E_SITES_UPGRADE}; do
        machines "upg-${type}" > "${state}/${type}.machines"
    done

    step "upgrade to this tree, capmox keeping its own sign-in"
    started=$(now)
    apply_module "${repo}" ''
    until_true 900 "every ProxmoxCluster referring to a Secret that exists" all_referenced
    result 2 "references written" "after $(($(now) - started)) s, the apply included"
    sleep 420
    compare "upgraded"

    step "capmox's own sign-in removed"
    TF_VAR_capmox_own_sign_in=false
    export TF_VAR_capmox_own_sign_in
    apply_module "${repo}" ''
    sleep 420
    compare "own sign-in removed"
    for type in ${KUBEHENGE_E2E_SITES_UPGRADE}; do
        if (replace_worker "upg-${type}"); then
            planes=$(machines "upg-${type}" | grep -v -- '-md-0' | one_line)
            result 2 "${type}, capmox through the relay" "a worker deleted and created, control plane now ${planes}"
        else
            result 2 "${type}, capmox through the relay" "FAILED to delete or create a worker: $(machines "upg-${type}" | one_line)"
        fi
    done
    vms one
}

image_digest() {
    pull=$(curl -fsS "https://ghcr.io/token?scope=repository:kubehenge/kubehenge:pull" | jq -r .token)
    curl -fsSI -H "Authorization: Bearer ${pull}" -H "Accept: application/vnd.oci.image.index.v1+json" \
        -H "Accept: application/vnd.oci.image.manifest.v1+json" \
        "https://ghcr.io/v2/kubehenge/kubehenge/manifests/$1" |
        tr -d '\r' | awk 'tolower($1) == "docker-content-digest:" { print $2 }'
}

upgrade() {
    step "the newest 0.8 release"
    tag=$(git -C "${repo}" ls-remote --tags origin 'v0.8.*' | sed -n 's|.*refs/tags/\(v0\.8\.[0-9]*\)$|\1|p' | sort -V | tail -n 1)
    [ -n "${tag}" ]
    git -C "${repo}" fetch -q --depth 1 origin "refs/tags/${tag}:refs/tags/${tag}"
    git -C "${repo}" worktree add -q --detach "${work}/release" "${tag}"
    make -s -C "${work}/release" build capi-operator-chart providers
    # A release's chart names its image, a checkout of its tag names none.
    (
        TF_VAR_controller_image=ghcr.io/kubehenge/kubehenge@$(image_digest "${tag}")
        export TF_VAR_controller_image
        apply_module "${work}/release" ''
    )
    "${tofu}" -chdir="${work}/mgmt" output -raw kubeconfig > "${KUBECONFIG}"
    new_namespace kubectl "${ns}"
    bounded 2 7200 proof2
    result 2 "release" "${tag}"
}

K3S_VERSION=$(upgrade_version k3s "${repo}")
export K3S_VERSION
case "${phase}" in
    all)
        : > "${results}"
        if [ -n "${KUBEHENGE_E2E_SITES_UPGRADE:-}" ]; then
            upgrade
        elif [ -n "${KUBEHENGE_E2E_SITES_OUTAGE:-}" ]; then
            outage
        else
            sites
        fi
        step "the results"
        cat "${results}"
        ! grep -qE '= (not concluded|could not run)' "${results}" || fail "a proof could not run"
        ;;
    proof1) proof1 ;;
    proof2) proof2 ;;
    proof3) proof3 ;;
    proof4) proof4 ;;
    delete) delete_proof "${DELETE:?}" ;;
    *) fail "unknown phase ${phase}" ;;
esac

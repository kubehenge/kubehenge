#!/bin/sh
set -eu

class=${1:?usage: $0 <ClusterClass> <version> <upgrade version>}
version=${2:?usage: $0 <ClusterClass> <version> <upgrade version>}
upgrade=${3:?usage: $0 <ClusterClass> <version> <upgrade version>}
: "${KUBECONFIG:?KUBECONFIG must point at the management cluster}"
: "${KUBEHENGE_PROXMOX_URL:?}" "${KUBEHENGE_PROXMOX_TOKEN:?}"
: "${KUBEHENGE_E2E_BRIDGE:?}" "${KUBEHENGE_E2E_ADDRESSES:?}" "${KUBEHENGE_E2E_PREFIX:?}" "${KUBEHENGE_E2E_GATEWAY:?}"
: "${KUBEHENGE_E2E_DNS:?}" "${KUBEHENGE_E2E_ENDPOINT:?}" "${KUBEHENGE_E2E_STORAGE:?}" "${KUBEHENGE_E2E_OIDC_ADDRESS:?}"
: "${KUBEHENGE_E2E_LOAD_BALANCER_ADDRESSES:?}"
: "${KUBEHENGE_E2E_BACKUP_TARGET:?}" "${KUBEHENGE_E2E_BACKUP_CA:?}" "${KUBEHENGE_E2E_BACKUP_CERT:?}" "${KUBEHENGE_E2E_BACKUP_KEY:?}"
load_balancer=${KUBEHENGE_E2E_LOAD_BALANCER:-metallb}
part=${KUBEHENGE_E2E_PART:-all}

# renovate: datasource=github-release-attachments depName=etcd-io/etcd
ETCD_VERSION=v3.7.5
ETCD_SHA256=c94423a71b2fd7ce4f291968ae7d7bc76194ee16b99d2d8a83001f25f64712b4

# shellcheck source=common.sh
. "$(dirname "$0")/common.sh"
# shellcheck source=providers-behind.sh
. "$(dirname "$0")/providers-behind.sh"
# shellcheck source=ci/room.sh
. "$(dirname "$0")/ci/room.sh"
# shellcheck source=cis-benchmark.sh
. "$(dirname "$0")/cis-benchmark.sh"
# shellcheck source=backups.sh
. "$(dirname "$0")/backups.sh"
# shellcheck source=interface-checks.sh
. "$(dirname "$0")/interface-checks.sh"
# shellcheck source=log-scan.sh
. "$(dirname "$0")/log-scan.sh"

cis=${KUBEHENGE_E2E_CIS:-true}
case ${cis} in
    true | false) ;;
    *) fail "KUBEHENGE_E2E_CIS is true or false, not ${cis}" ;;
esac

work=$(mktemp -d)
make -s -C "$(dirname "$0")/../.." build > /dev/null
kubehenge="$(dirname "$0")/../../dist/kubehenge"
distribution=$(echo "${class}" | sed 's/^kubehenge-//')
hardening_off=false
[ "${distribution}" != rke2 ] || hardening_off=${cis}
case ${part}-${distribution} in
    all-*) addons='headlamp kyverno istio monitoring logs backups certManager argocd' ;;
    lifecycle-* | etcd-rke2 | etcd-k3s | machines-rke2 | machines-k3s) addons='' ;;
    addons-a-*) addons='headlamp monitoring logs certManager' ;;
    addons-b-k3s) addons='kyverno istio backups argocd' ;;
    addons-b-rke2) addons='kyverno' ;;
    addons-b-*) addons='kyverno backups' ;;
    addons-c-rke2) addons='istio backups' ;;
    addons-c-kubeadm | addons-c-talos) addons='istio argocd' ;;
    addons-d-rke2) addons='argocd' ;;
    *)
        echo "KUBEHENGE_E2E_PART is lifecycle, addons-a or addons-b, addons-c but on k3s, addons-d on RKE2, or etcd or machines on RKE2 and k3s, not ${part}" >&2
        exit 2
        ;;
esac
case ${part} in
    all | lifecycle) restores_etcd=true replaces_machines=true ;;
    machines) restores_etcd=false replaces_machines=true ;;
    *) restores_etcd=true replaces_machines=false ;;
esac
by_command=false
if [ "${part}" = machines ] && [ -n "${KUBEHENGE_E2E_NAMESPACE:-}" ]; then
    by_command=true
fi
on() {
    case " ${addons} " in
        *" $1 "*) ;;
        *) return 1 ;;
    esac
}
suffix=$(head -c 4 /dev/urandom | od -An -tx1 | tr -d ' \n')
name=e2e-${distribution}-${suffix}
ns=${KUBEHENGE_E2E_NAMESPACE:-${name}}
issuer_pid=
grafana_pid=
recorder_pid=
interface_pid=
metrics_pid=
health_pid=
ha_rule=''
ha_vmid=''
ha_node=''
cni_state() {
    case ${KUBEHENGE_E2E_CNI:-} in
        calico | cilium) ;;
        *) return 0 ;;
    esac
    # shellcheck disable=SC2310 # a cluster whose kubeconfig cannot be read has no state to show.
    state_kubeconfig || return 0
    printf '\n%s:\n' "${KUBEHENGE_E2E_CNI}"
    if [ "${KUBEHENGE_E2E_CNI}" = calico ]; then
        KUBECONFIG=${work}/state kubectl get tigerastatus -o wide 2>&1 || true
        KUBECONFIG=${work}/state kubectl -n tigera-operator logs deployment/tigera-operator --tail=40 2>&1 || true
        return 0
    fi
    agents=$(KUBECONFIG=${work}/state kubectl -n kube-system get pods -l k8s-app=cilium -o name 2> /dev/null) || true
    monitors=
    for agent in ${agents}; do
        KUBECONFIG=${work}/state kubectl -n kube-system exec "${agent}" -c cilium-agent -- timeout 20 cilium-dbg monitor --type drop > "${work}/drops-${agent##*/}" 2>&1 &
        monitors="${monitors} $!"
    done
    sleep 3
    for _ in 1 2 3; do
        KUBECONFIG=${work}/state kubectl get --raw '/api/v1/namespaces/headlamp/services/http:headlamp:80/proxy/clusters/main/api/v1/pods?limit=1' > /dev/null 2>&1 || true
        sleep 2
    done
    # shellcheck disable=SC2086 # one process ID per word
    [ -z "${monitors}" ] || wait ${monitors} || true
    for agent in ${agents}; do
        printf '%s drops:\n' "${agent}"
        tail -n 40 "${work}/drops-${agent##*/}" || true
    done
    KUBECONFIG=${work}/state kubectl -n headlamp logs deployment/headlamp --tail=30 2>&1 || true
}
state_kubeconfig() {
    kubectl -n "${ns}" get secret "${name}-kubeconfig" -o jsonpath='{.data.value}' 2> /dev/null | base64 -d > "${work}/state"
}
cleanup() {
    status=$?
    [ "${status}" -eq 0 ] || cni_state
    # shellcheck disable=SC2310 # a cluster whose kubeconfig cannot be read has no state to show.
    if [ "${status}" -ne 0 ] && on argocd && state_kubeconfig; then
        flux_state "${work}/state"
    fi
    [ -z "${issuer_pid}" ] || kill "${issuer_pid}" 2> /dev/null || true
    [ -z "${interface_pid}" ] || kill "${interface_pid}" 2> /dev/null || true
    [ -z "${grafana_pid}" ] || kill "${grafana_pid}" 2> /dev/null || true
    [ -z "${s3_pid}" ] || seaweedfs_stop "${s3_pid}"
    [ -z "${recorder_pid}" ] || kill "${recorder_pid}" 2> /dev/null || true
    [ -z "${metrics_pid}" ] || kill "${metrics_pid}" 2> /dev/null || true
    [ -z "${health_pid}" ] || kill "${health_pid}" 2> /dev/null || true
    # shellcheck disable=SC2310 # each removal is tried, whatever happened to those before it
    remove_ha_rule || true
    # shellcheck disable=SC2310 # as above.
    remove_overcommit || true
    # shellcheck disable=SC2310 # as above.
    remove_unseen_bridge || true
    [ -z "${ntp_blocked:-}" ] || sh -c "${KUBEHENGE_E2E_NTP_UNBLOCK:-}" || true
    # shellcheck disable=SC2310 # best effort: a failed restore must not hide the run's own status.
    [ -z "${datacenter_before:-}" ] || datacenter_firewall "${datacenter_before}" 2> /dev/null || true
    [ "${status}" -eq 0 ] || seaweedfs_errors "${work}"
    if [ "${status}" -ne 0 ] && [ -n "${KUBEHENGE_E2E_NAMESPACE:-}" ]; then
        printf '\nleaving cluster %s/%s for inspection; delete it with: kubectl -n %s annotate cluster %s kubehenge.dev/allow-deletion=true && kubectl -n %s delete cluster %s\n' "${ns}" "${name}" "${ns}" "${name}" "${ns}" "${name}"
    elif [ "${status}" -ne 0 ]; then
        printf '\nleaving cluster %s/%s for inspection; delete it with: kubectl -n %s annotate clusters --all kubehenge.dev/allow-deletion=true && kubectl delete namespace %s\n' "${ns}" "${name}" "${ns}" "${ns}"
    fi
    rm -rf "${work}"
}
trap cleanup EXIT

curl_ca=
[ -n "${KUBEHENGE_PROXMOX_CA:-}" ] && curl_ca="--cacert ${KUBEHENGE_PROXMOX_CA}"
# shellcheck disable=SC2086 # curl_ca is empty or one option and its argument.
pve() { curl -sS --fail ${curl_ca} -H "Authorization: PVEAPIToken=${KUBEHENGE_PROXMOX_TOKEN}" "$@"; }
pve_get() { pve "${KUBEHENGE_PROXMOX_URL}/api2/json/$1"; }
pve_post() {
    api_path=$1
    shift
    pve -X POST "$@" "${KUBEHENGE_PROXMOX_URL}/api2/json/${api_path}" > /dev/null
}
# Proxmox VE answers 500 without starting the task when another one ends at that moment.
pve_delete() { pve --retry 3 --retry-delay 2 -X DELETE "${KUBEHENGE_PROXMOX_URL}/api2/json/$1" > /dev/null; }
vm_protection() { pve -X PUT -d "protection=$1" "${KUBEHENGE_PROXMOX_URL}/api2/json/nodes/${node}/qemu/${vmid}/config" > /dev/null; }
remove_unseen_bridge() {
    [ -n "${unseen_bridge_node:-}" ] || return 0
    pve_delete "nodes/${unseen_bridge_node}/network"
    unseen_bridge_node=
}
remove_overcommit() {
    [ -n "${overcommit_vmid:-}" ] || return 0
    pve_delete "nodes/${overcommit_node}/qemu/${overcommit_vmid}?purge=1"
    overcommit_vmid=''
}
datacenter_before=
datacenter_firewall() {
    [ -n "${datacenter_before}" ] || datacenter_before=$(pve_get cluster/firewall/options | jq -r '.data.enable // 0')
    pve -X PUT -d "enable=$1" "${KUBEHENGE_PROXMOX_URL}/api2/json/cluster/firewall/options" > /dev/null
}
remove_ha_rule() {
    [ -n "${ha_vmid}" ] || return 0
    pve_delete "cluster/ha/rules/${ha_rule}"
    pve_delete "cluster/ha/resources/vm:${ha_vmid}"
    pve_delete "nodes/${ha_node}/qemu/${ha_vmid}?purge=1"
    ha_vmid=''
}
wl() { KUBECONFIG="${work}/workload" kubectl "$@"; }
node_boot() { wl get node "$1" -o jsonpath='{.status.nodeInfo.bootID}'; }
new_boot() {
    # shellcheck disable=SC2310 # polled; a failed read is a no.
    seen=$(wl get node "$1" -o jsonpath='{.status.nodeInfo.bootID} {.status.conditions[?(@.type=="Ready")].status}') || return 1
    [ "${seen% *}" != "$2" ] && [ "${seen##* }" = True ]
}
reboot_machine() {
    booting=$(kubectl -n "${ns}" get machine "$1" -o jsonpath='{.status.nodeRef.name}')
    booting_infra=$(kubectl -n "${ns}" get machine "$1" -o jsonpath='{.spec.infrastructureRef.name}')
    booting_vmid=$(kubectl -n "${ns}" get proxmoxmachine "${booting_infra}" -o jsonpath='{.spec.virtualMachineID}')
    booting_host=$(kubectl -n "${ns}" get proxmoxmachine "${booting_infra}" -o jsonpath='{.status.proxmoxNode}')
    boot_before=$(node_boot "${booting}")
    pve_post "nodes/${booting_host}/qemu/${booting_vmid}/status/reboot"
    until_true 900 "${booting} ready after a new boot" new_boot "${booting}" "${boot_before}"
}
none_of() {
    # shellcheck disable=SC2310 # polled; a failed read is a no.
    names=$(wl get "$@" -o name) && [ -z "${names}" ]
}
json_list() { printf '%s' "$1" | jq -R 'split(",")'; }
guest() {
    request=$(jq -cn --arg c "$3" '{command: ["sh", "-c", $c]}')
    # shellcheck disable=SC2310 # guest is polled with set -e off, so a failed request is returned.
    pid=$(pve -X POST -H 'Content-Type: application/json' -d "${request}" \
        "${KUBEHENGE_PROXMOX_URL}/api2/json/nodes/$1/qemu/$2/agent/exec" | jq -r .data.pid) || return 1
    tries=0
    # shellcheck disable=SC2310 # polled until the command has exited; a failed request is tried again.
    until result=$(pve_get "nodes/$1/qemu/$2/agent/exec-status?pid=${pid}") &&
        printf '%s' "${result}" | jq -e '.data.exited == 1' > /dev/null; do
        tries=$((tries + 1))
        [ "${tries}" -lt 60 ] || return 1
        sleep 1
    done
    printf '%s' "${result}" | jq -r '.data."out-data" // ""'
    printf '%s' "${result}" | jq -e '.data.exitcode == 0' > /dev/null
}
on_machines() {
    machines_status=0
    for m in $1; do
        pm=$(kubectl -n "${ns}" get machine "${m}" -o jsonpath='{.spec.infrastructureRef.name}')
        pm_node=$(kubectl -n "${ns}" get proxmoxmachine "${pm}" -o jsonpath='{.status.proxmoxNode}')
        pm_vmid=$(kubectl -n "${ns}" get proxmoxmachine "${pm}" -o jsonpath='{.spec.virtualMachineID}')
        # shellcheck disable=SC2310 # guest returns each failure itself.
        guest "${pm_node}" "${pm_vmid}" "$2" || machines_status=1
    done
    return "${machines_status}"
}
worker_calm() {
    worker_machines=$(kubectl -n "${ns}" get machines -l cluster.x-k8s.io/deployment-name -o jsonpath='{.items[*].metadata.name}')
    [ -n "${worker_machines}" ] || return 1
    on_machines "${worker_machines}" "awk '/^some/ { split(\$2, a, \"=\"); exit a[2] >= 10 }' /proc/pressure/cpu"
}
vm_weigh() {
    before=$(pve_get "nodes/$1/qemu/$2/config" | jq -r '.data.cpuunits // ""')
    printf '%s %s %s\n' "$1" "$2" "${before}" >> "${work}/cpuunits"
    pve -X PUT -d cpuunits=10000 "${KUBEHENGE_PROXMOX_URL}/api2/json/nodes/$1/qemu/$2/config" > /dev/null
}
vm_cpuunits() {
    if [ "$1" = set ]; then
        for m in $(kubectl -n "${ns}" get machines -o jsonpath='{.items[*].metadata.name}'); do
            pm=$(kubectl -n "${ns}" get machine "${m}" -o jsonpath='{.spec.infrastructureRef.name}')
            pm_node=$(kubectl -n "${ns}" get proxmoxmachine "${pm}" -o jsonpath='{.status.proxmoxNode}')
            pm_vmid=$(kubectl -n "${ns}" get proxmoxmachine "${pm}" -o jsonpath='{.spec.virtualMachineID}')
            [ -n "${pm_node}" ] && [ -n "${pm_vmid}" ] || fail "Machine ${m} has no VM to weigh"
            vm_weigh "${pm_node}" "${pm_vmid}"
        done
        all_vms=$(pve_get "cluster/resources?type=vm")
        mgmt_nodes=$(kubectl get nodes -o json | jq -r '.items[] | "\(.metadata.name) \(.status.nodeInfo.systemUUID | ascii_downcase)"')
        while read -r mgmt_name mgmt_uuid; do
            for vm in $(printf '%s' "${all_vms}" | jq -r --arg n "${mgmt_name}" '.data[] | select(.type == "qemu" and .name == $n) | "\(.node)/\(.vmid)"'); do
                smbios=$(pve_get "nodes/${vm%/*}/qemu/${vm#*/}/config" | jq -r '.data.smbios1 // "" | ascii_downcase')
                case "${smbios}" in *"uuid=${mgmt_uuid}"*) vm_weigh "${vm%/*}" "${vm#*/}" ;; *) ;; esac
            done
        done << EOF
${mgmt_nodes}
EOF
        return 0
    fi
    [ -f "${work}/cpuunits" ] || return 0
    while read -r pm_node pm_vmid before; do
        # shellcheck disable=SC2310 # the scale-down may remove this worker, not the new one.
        pve_get "nodes/${pm_node}/qemu/${pm_vmid}/config" > /dev/null 2>&1 || continue
        if [ -n "${before}" ]; then
            pve -X PUT -d "cpuunits=${before}" "${KUBEHENGE_PROXMOX_URL}/api2/json/nodes/${pm_node}/qemu/${pm_vmid}/config" > /dev/null
        else
            pve -X PUT -d delete=cpuunits "${KUBEHENGE_PROXMOX_URL}/api2/json/nodes/${pm_node}/qemu/${pm_vmid}/config" > /dev/null
        fi
    done < "${work}/cpuunits"
    rm "${work}/cpuunits"
}
b64url() { base64 -w0 | tr '+/' '-_' | tr -d '='; }

step "an OpenID issuer for the cluster to trust"
issuer="https://${KUBEHENGE_E2E_OIDC_ADDRESS}:${KUBEHENGE_E2E_OIDC_PORT:-8943}"
mkdir -p "${work}/issuer/.well-known"
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 -subj /CN=kubehenge-e2e-ca \
    -keyout "${work}/ca.key" -out "${work}/ca.crt" 2> /dev/null
openssl req -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj /CN=kubehenge-e2e-issuer \
    -keyout "${work}/tls.key" -out "${work}/tls.csr" 2> /dev/null
printf 'subjectAltName = IP:%s\nextendedKeyUsage = serverAuth\n' "${KUBEHENGE_E2E_OIDC_ADDRESS}" > "${work}/san.cnf"
openssl x509 -req -in "${work}/tls.csr" -CA "${work}/ca.crt" -CAkey "${work}/ca.key" -CAcreateserial -CAserial "${work}/ca.srl" \
    -days 1 -extfile "${work}/san.cnf" -out "${work}/tls.crt" 2> /dev/null
openssl genrsa -out "${work}/signing.key" 2048 2> /dev/null
openssl genrsa -out "${work}/other.key" 2048 2> /dev/null
modulus=$(openssl rsa -in "${work}/signing.key" -noout -modulus | cut -d= -f2)
n=$(python3 -c 'import sys; sys.stdout.buffer.write(bytes.fromhex(sys.argv[1]))' "${modulus}" | b64url)
printf '{"keys":[{"kty":"RSA","alg":"RS256","use":"sig","kid":"e2e","n":"%s","e":"AQAB"}]}' "${n}" > "${work}/issuer/jwks.json"
jq -n --arg i "${issuer}" '{issuer: $i, jwks_uri: ($i + "/jwks.json"), authorization_endpoint: ($i + "/auth"),
    response_types_supported: ["id_token"], subject_types_supported: ["public"], id_token_signing_alg_values_supported: ["RS256"]}' \
    > "${work}/issuer/.well-known/openid-configuration"
python3 -c '
import http.server, ssl, sys, functools
handler = functools.partial(http.server.SimpleHTTPRequestHandler, directory=sys.argv[1])
s = http.server.ThreadingHTTPServer(("0.0.0.0", int(sys.argv[2])), handler)
c = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER); c.load_cert_chain(sys.argv[3], sys.argv[4])
s.socket = c.wrap_socket(s.socket, server_side=True)
s.serve_forever()' "${work}/issuer" "${KUBEHENGE_E2E_OIDC_PORT:-8943}" "${work}/tls.crt" "${work}/tls.key" > "${work}/issuer.log" 2>&1 &
issuer_pid=$!
until_true 30 "the issuer answers" curl -sS --fail --cacert "${work}/ca.crt" -o /dev/null "${issuer}/.well-known/openid-configuration"

id_token() {
    now=$(date +%s)
    head=$(printf '{"alg":"RS256","kid":"e2e","typ":"JWT"}' | b64url)
    body=$(jq -cn --arg i "${issuer}" --arg a "$1" --argjson t "${now}" \
        '{iss: $i, aud: $a, sub: "e2e", email: "e2e@example.org", email_verified: true, groups: ["e2e"], iat: $t, exp: ($t + 600)}' | b64url)
    sig=$(printf '%s.%s' "${head}" "${body}" | openssl dgst -sha256 -sign "$2" | b64url)
    printf '%s.%s.%s' "${head}" "${body}" "${sig}"
}
signed_in() {
    server=$(wl config view --minify -o jsonpath='{.clusters[0].cluster.server}')
    if out=$(kubectl --kubeconfig=/dev/null --server="${server}" \
        --certificate-authority="${work}/workload-ca" --token="$1" auth whoami -o json 2>&1); then
        printf '%s' "${out}" | jq -c '{user: .status.userInfo.username, groups: [.status.userInfo.groups[] | select(startswith("oidc:"))]}'
        return
    fi
    case ${out} in
        *"You must be logged in to the server (Unauthorized)"*) ;;
        *) fail "asking the API server who a token's bearer is: ${out}" ;;
    esac
}
check_sign_in() {
    wl config view --minify --raw -o jsonpath='{.clusters[0].cluster.certificate-authority-data}' | base64 -d > "${work}/workload-ca"
    until_true 600 "the API server is ready" sh -c "KUBECONFIG=${work}/workload kubectl get --raw /readyz >/dev/null 2>&1"
    server=$(wl config view --minify -o jsonpath='{.clusters[0].cluster.server}')
    for path in /readyz /version; do
        code=$(curl -sS --cacert "${work}/workload-ca" -o /dev/null -w '%{http_code}' "${server}${path}")
        case ${distribution}${path} in
            kubeadm/readyz | talos/readyz) want=200 ;;
            *) want=401 ;;
        esac
        [ "${code}" = "${want}" ] || fail "a request without credentials to ${path} got ${code}, not ${want}"
    done
    token=$(id_token kubehenge-e2e "${work}/signing.key")
    got=$(signed_in "${token}")
    [ "${got}" = '{"user":"oidc:e2e@example.org","groups":["oidc:e2e"]}' ] || fail "an ID token signed in as ${got}"
    token=$(id_token someone-else "${work}/signing.key")
    got=$(signed_in "${token}")
    [ -z "${got}" ] || fail "a token for another audience was accepted"
    token=$(id_token kubehenge-e2e "${work}/other.key")
    got=$(signed_in "${token}")
    [ -z "${got}" ] || fail "a token signed by another key was accepted"
    # shellcheck disable=SC2310 # the account is there from the check before the upgrade; wl wraps one kubectl call.
    wl -n default create serviceaccount e2e-oidc > /dev/null 2>&1 || true
    token=$(wl -n default create token e2e-oidc --duration=10m)
    got=$(signed_in "${token}")
    bearer=$(printf '%s' "${got}" | jq -r .user)
    [ "${bearer}" = system:serviceaccount:default:e2e-oidc ] ||
        fail "ServiceAccount tokens no longer work beside the identity provider"
}

cluster_network() {
    [ -n "${KUBEHENGE_E2E_PODS:-}${KUBEHENGE_E2E_SERVICES:-}" ] || return 0
    echo "  clusterNetwork:"
    if [ -n "${KUBEHENGE_E2E_PODS:-}" ]; then
        echo "    pods: {cidrBlocks: [${KUBEHENGE_E2E_PODS}]}"
    fi
    if [ -n "${KUBEHENGE_E2E_SERVICES:-}" ]; then
        echo "    services: {cidrBlocks: [${KUBEHENGE_E2E_SERVICES}]}"
    fi
}

serve_interface() {
    openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 -subj /CN=127.0.0.1 \
        -addext subjectAltName=IP:127.0.0.1 -keyout "${work}/interface.key" -out "${work}/interface.crt" 2> /dev/null
    KUBECONFIG=${creator_config} "${kubehenge}" serve --listen 127.0.0.1:18443 \
        --tls-cert "${work}/interface.crt" --tls-key "${work}/interface.key" > "${work}/interface.log" 2>&1 &
    interface_pid=$!
    export KUBEHENGE_LOGIN_FILE="${work}/login.json"
    until_true 60 "kubehenge login to the interface, with the token" logged_in
}
logged_in() { "${kubehenge}" login https://127.0.0.1:18443 --ca "${work}/interface.crt" > /dev/null; }
kh_all() { "${kubehenge}" cluster "$@"; }
kh() { kh_all "$@" -n "${ns}"; }

step "create ${ns}/${name} from ${class} at ${version}"
if [ -n "${KUBEHENGE_E2E_NAMESPACE:-}" ]; then
    kubectl -n kubehenge-system get configmap kubehenge-interface -o jsonpath='{.data.namespaces}' |
        jq -e --arg n "${ns}" 'index($n) > 0' > /dev/null || fail "the interface is not given namespace ${ns}"
    kubectl config view --raw --minify -o jsonpath='{.clusters[0].cluster.certificate-authority-data}' | base64 -d > "${work}/management-ca.crt"
    management_server=$(kubectl config view --minify -o jsonpath='{.clusters[0].cluster.server}')
    interface_token=$(kubectl -n kubehenge-system create token kubehenge-interface --duration=4h)
    creator_config="${work}/interface.kubeconfig"
    kubectl --kubeconfig "${creator_config}" config set-cluster management --server="${management_server}" \
        --certificate-authority="${work}/management-ca.crt" --embed-certs > /dev/null
    kubectl --kubeconfig "${creator_config}" config set-credentials interface --token="${interface_token}" > /dev/null
    kubectl --kubeconfig "${creator_config}" config set-context interface --cluster=management --user=interface > /dev/null
    kubectl --kubeconfig "${creator_config}" config use-context interface > /dev/null
    creator() { kubectl --kubeconfig "${creator_config}" "$@"; }
    in_namespace=$(kubectl --kubeconfig "${creator_config}" auth can-i create clusters.cluster.x-k8s.io -n "${ns}" || true)
    in_default=$(kubectl --kubeconfig "${creator_config}" auth can-i create clusters.cluster.x-k8s.io -n default || true)
    [ "${in_namespace}" = yes ] || fail "the interface may not create clusters in ${ns}"
    [ "${in_default}" = no ] || fail "the interface may create clusters in default"
else
    kubectl create namespace "${ns}"
    creator() { kubectl "$@"; }
fi
network_spec=$(cluster_network)
addresses=$(json_list "${KUBEHENGE_E2E_ADDRESSES}")
dns_servers=$(json_list "${KUBEHENGE_E2E_DNS}")
load_balancer_addresses=$(json_list "${KUBEHENGE_E2E_LOAD_BALANCER_ADDRESSES}")
endpoint=${KUBEHENGE_E2E_ENDPOINT}
endpoint_record=A
endpoint_family=IPv4
endpoint_host=${endpoint}
ip_families=${KUBEHENGE_E2E_IP_FAMILIES:-}
load_balancer_both=${KUBEHENGE_E2E_LOAD_BALANCER_ADDRESSES}
network_families=
case ${ip_families} in
    '') ;;
    IPv4,IPv6 | IPv6,IPv4)
        : "${KUBEHENGE_E2E_IPV6_PREFIX:?}" "${KUBEHENGE_E2E_IPV6_GATEWAY:?}" "${KUBEHENGE_E2E_IPV6_DNS:?}"
        : "${KUBEHENGE_E2E_IPV6_ENDPOINT:?}" "${KUBEHENGE_E2E_IPV6_ADDRESSES:?}" "${KUBEHENGE_E2E_IPV6_LOAD_BALANCER_ADDRESSES:?}"
        dns_both="${KUBEHENGE_E2E_DNS},${KUBEHENGE_E2E_IPV6_DNS}"
        load_balancer_both="${KUBEHENGE_E2E_LOAD_BALANCER_ADDRESSES},${KUBEHENGE_E2E_IPV6_LOAD_BALANCER_ADDRESSES}"
        if [ "${ip_families%%,*}" = IPv6 ]; then
            endpoint=${KUBEHENGE_E2E_IPV6_ENDPOINT}
            endpoint_record=AAAA
            endpoint_family=IPv6
            endpoint_host="[${endpoint}]"
            dns_both="${KUBEHENGE_E2E_IPV6_DNS},${KUBEHENGE_E2E_DNS}"
            load_balancer_both="${KUBEHENGE_E2E_IPV6_LOAD_BALANCER_ADDRESSES},${KUBEHENGE_E2E_LOAD_BALANCER_ADDRESSES}"
        fi
        dns_servers=$(json_list "${dns_both}")
        load_balancer_addresses=$(json_list "${load_balancer_both}")
        families_list=$(json_list "${ip_families}")
        ipv6_addresses=$(json_list "${KUBEHENGE_E2E_IPV6_ADDRESSES}")
        network_families=$(printf '          ipFamilies: %s\n          ipv6:\n            addresses: %s\n            prefix: %s\n            gateway: "%s"' \
            "${families_list}" "${ipv6_addresses}" "${KUBEHENGE_E2E_IPV6_PREFIX}" "${KUBEHENGE_E2E_IPV6_GATEWAY}")
        ;;
    *) fail "KUBEHENGE_E2E_IP_FAMILIES is IPv4,IPv6 or IPv6,IPv4, not ${ip_families}" ;;
esac
cni_variable=
if [ -n "${KUBEHENGE_E2E_CNI:-}" ]; then
    cni_variable=$(printf '      - name: cni\n        value: %s\n' "${KUBEHENGE_E2E_CNI}")
fi
talos_variable=
own_registry=
if [ -n "${KUBEHENGE_E2E_REGISTRY:-}" ]; then
    own_registry=$(printf '      - name: registryMirrors\n        value: [{registry: ghcr.io, endpoints: ["http://%s"]}]\n' "${KUBEHENGE_E2E_REGISTRY}")
fi
node_os=
node_release=
fips=false
if [ "${distribution}" = talos ]; then
    [ -z "${KUBEHENGE_E2E_NODE_OS:-}" ] || fail "Talos nodes run Talos, not ${KUBEHENGE_E2E_NODE_OS}"
    talos_from=${KUBEHENGE_E2E_TALOS_VERSION:?the Talos release the cluster starts on}
    talos_to=${KUBEHENGE_E2E_TALOS_UPGRADE:?the Talos release its nodes are upgraded to}
    talos_variable=$(printf '      - name: talosVersion\n        value: %s\n' "${talos_from}")
    echo "nodes on Talos ${talos_from}"
else
    node_os=$(kubectl -n kubehenge-system get clusterclass "${class}" -o json |
        jq -r '.spec.variables[] | select(.name == "nodeOS") | .schema.openAPIV3Schema.default | "\(.family)-\(.release)"')
    if [ -n "${KUBEHENGE_E2E_NODE_OS:-}" ]; then
        node_os=${KUBEHENGE_E2E_NODE_OS}
        case ${node_os} in
            *-fips) fips=true ;;
            *) ;;
        esac
        node_release=${node_os#*-}
        node_release=${node_release%-fips}
        cni_variable=$(printf '%s\n      - name: nodeOS\n        value: {family: %s, release: "%s", fips: %s}\n' "${cni_variable}" "${node_os%%-*}" "${node_release}" "${fips}")
    fi
    node_release=${node_os#*-}
    node_release=${node_release%-fips}
    echo "nodes on ${node_os}"
fi
oidc=$(jq -cn --arg i "${issuer}" --rawfile ca "${work}/ca.crt" '[{issuerURL: $i, clientID: "kubehenge-e2e", certificateAuthority: $ca}]')
class_json=$(kubectl -n kubehenge-system get clusterclass "${class}" -o json)
# shellcheck disable=SC2086 # one add-on per word.
sized_for=$(jq -cn '$ARGS.positional + ["loadBalancer", "rancherAgent"]' --args ${addons})
sized_gitops=false
# shellcheck disable=SC2310 # on only answers whether the run switches the add-on on.
if on argocd; then
    sized_gitops=true
fi
release_mirror=$(release_mirror_variable)
worker_need=$(worker_need_for "${class_json}" "${sized_for}" "${sized_gitops}" "${KUBEHENGE_E2E_CNI:-}")
worker_memory=${KUBEHENGE_E2E_WORKER_MEMORY:-$(worker_memory_for "${class_json}" "${sized_for}" "${sized_gitops}" "${KUBEHENGE_E2E_CNI:-}")}
worker_cores=${KUBEHENGE_E2E_WORKER_CORES:-$(printf '%s' "${class_json}" | jq -r --argjson on "${sized_for}" '
    (.metadata.annotations["kubehenge.dev/addon-cpu"] | fromjson) as $addon
    | (.metadata.annotations["kubehenge.dev/node-cpu"] | fromjson) as $node
    | [(.spec.variables[] | select(.name == "workerMachine") | .schema.openAPIV3Schema.properties.cores.minimum),
        (($node.worker + ($node.workers // 0) + ([$on[] | if . == "argocd" then ([$addon.argocd, $addon.flux] | max) else $addon[.] end] | add)) / 1000 | ceil)]
    | max')}
control_plane_need=$(printf '%s' "${class_json}" | jq -r --argjson on "${sized_for}" --arg cni "${KUBEHENGE_E2E_CNI:-}" '
    (.metadata.annotations["kubehenge.dev/addon-control-plane-memory"] // "{}" | fromjson) as $grows
    | (.metadata.annotations["kubehenge.dev/cni-control-plane-memory"] // "{}" | fromjson) as $cnis
    | (.metadata.annotations["kubehenge.dev/node-memory"] | fromjson) as $node
    | $node.controlPlane + ([$on[] | $grows[.] // 0] | add) + ($cnis[$cni] // 0)')
control_plane_memory=${KUBEHENGE_E2E_CONTROL_PLANE_MEMORY:-$(printf '%s' "${class_json}" | jq -r --argjson need "${control_plane_need}" '
    [(.metadata.annotations["kubehenge.dev/control-plane-sizes"] | fromjson | map(select(.workers <= 1)) | last | .memoryMiB),
        (.spec.variables[] | select(.name == "controlPlaneMachine") | .schema.openAPIV3Schema.properties.memoryMiB.minimum),
        $need]
    | max')}
echo "workers with ${worker_memory} MiB of memory and ${worker_cores} cores, the control plane with ${control_plane_memory} MiB"
if [ -n "${KUBEHENGE_E2E_BALLOON_FILE:-}" ]; then
    balloon_floor "${worker_need}" "${worker_memory}"
    worker_floor=${floor}
    balloon_floor "${control_plane_need}" "${control_plane_memory}"
    printf '%s-md-* %s\n%s-* %s\n' "${name}" "${worker_floor}" "${name}" "${floor}" > "${KUBEHENGE_E2E_BALLOON_FILE}"
fi
cat > "${work}/cluster.yaml" << EOF
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: ${name}
  namespace: ${ns}
spec:
${network_spec}
  topology:
    classRef:
      name: ${class}
      namespace: kubehenge-system
    version: ${version}
    controlPlane:
      replicas: 1
    workers:
      machineDeployments:
        - class: worker
          name: md-0
          replicas: 1
    variables:
      - name: controlPlaneEndpoint
        value: "${endpoint}"
      - name: network
        value:
          bridge: ${KUBEHENGE_E2E_BRIDGE}
          addresses: ${addresses}
          prefix: ${KUBEHENGE_E2E_PREFIX}
          gateway: ${KUBEHENGE_E2E_GATEWAY}
          dnsServers: ${dns_servers}
${network_families}
      - name: storage
        value: ${KUBEHENGE_E2E_STORAGE}
      # From the start: on k3s, switching it on later replaces the control planes.
      - name: loadBalancer
        value: {enabled: true, implementation: ${load_balancer}, addresses: ${load_balancer_addresses}}
      - name: controlPlaneMachine
        value: {memoryMiB: ${control_plane_memory}, cores: ${KUBEHENGE_E2E_CONTROL_PLANE_CORES:-2}}
      - name: workerMachine
        value: {memoryMiB: ${worker_memory}, cores: ${worker_cores}}
${cni_variable}
${talos_variable}
${own_registry}
${release_mirror}
      - name: oidc
        value: ${oidc}
      # The strictest level from the start, so that every component Kubehenge installs is seen to
      # run under it, or to sit in a namespace it exempts, and every add-on to work hardened.
      - name: podSecurity
        value: {admission: restricted}
      - name: cis
        value: ${cis}
      # The test upgrades the cluster itself. Talos's automatic patch upgrades would start whenever a
      # run reaches the default window, 02:00 to 06:00 UTC, since its nodes start a patch behind.
      - name: upgrades
        value: {mode: "off", nodeImages: false}
EOF
if [ -n "${KUBEHENGE_E2E_UNSEEN_BRIDGE:-}" ]; then
    unseen=${KUBEHENGE_E2E_UNSEEN_BRIDGE}
    step "bridge ${unseen}, which the controller's token may not see, is not offered to it, and a cluster naming it is refused"
    unseen_bridge_node=$(pve_get nodes | jq -r '[.data[] | select(.status == "online") | .node][0]')
    pve_post "nodes/${unseen_bridge_node}/network" --data-urlencode "iface=${unseen}" --data-urlencode type=bridge
    # shellcheck disable=SC2310 # its failure is the message.
    pve_get "nodes/${unseen_bridge_node}/network?type=any_bridge" | jq -e --arg b "${unseen}" 'any(.data[]; .iface == $b)' > /dev/null ||
        fail "the administrator is not shown bridge ${unseen} on ${unseen_bridge_node}"
    controller=$(controller_token)
    # shellcheck disable=SC2086 # curl_ca is empty or one option and its argument.
    offered=$(curl -sS --fail ${curl_ca} -H "Authorization: PVEAPIToken=${controller}" \
        "${KUBEHENGE_PROXMOX_URL}/api2/json/nodes/${unseen_bridge_node}/network?type=any_bridge" | jq -c '[.data[].iface]')
    printf '%s' "${offered}" | jq -e --arg own "${KUBEHENGE_E2E_BRIDGE}" --arg b "${unseen}" 'index($own) != null and index($b) == null' > /dev/null ||
        fail "the controller's token is offered the bridges ${offered}, not ${KUBEHENGE_E2E_BRIDGE} without ${unseen}"
    webhook_retried creator create --dry-run=server -f "${work}/cluster.yaml" > /dev/null
    sed "s/^\( *bridge: \)${KUBEHENGE_E2E_BRIDGE}\$/\1${unseen}/" "${work}/cluster.yaml" > "${work}/unseen.yaml"
    # shellcheck disable=SC2310 # the refusal is what is looked for.
    if refusal=$(webhook_retried creator create --dry-run=server -f "${work}/unseen.yaml" 2>&1); then
        fail "a cluster on bridge ${unseen}, which the controller's token may not see, is accepted"
    fi
    case ${refusal} in
        *"value.bridge: Unsupported value: "*"${unseen}"*"supported values: \"${KUBEHENGE_E2E_BRIDGE}\""*) ;;
        *) fail "the refusal of bridge ${unseen} does not name it and ${KUBEHENGE_E2E_BRIDGE}: ${refusal}" ;;
    esac
    remove_unseen_bridge
fi
if [ "${by_command}" = true ]; then
    serve_interface
    kh_all create --from "${work}/cluster.yaml" --no-wait
else
    webhook_retried creator create -f "${work}/cluster.yaml"
fi
available_or_failed() {
    if kubectl -n "${ns}" get proxmoxmachines -l "cluster.x-k8s.io/cluster-name=${name}" -o json |
        jq -e '[.items[].status | .. | objects | select(.reason? == "VMProvisionFailed")] | length > 0' > /dev/null; then
        kubectl -n "${ns}" get proxmoxmachines -l "cluster.x-k8s.io/cluster-name=${name}" -o yaml >&2
        fail "a VM of ${name} failed to provision"
    fi
    kubectl -n "${ns}" wait --for=condition=Available "cluster/${name}" --timeout=1s > /dev/null 2>&1
}
if [ "${by_command}" = true ]; then
    # shellcheck disable=SC2310 # the command's status is what is checked.
    if ! kh wait "${name}" --for ready --timeout 20m; then
        kubectl -n "${ns}" get proxmoxmachines -l "cluster.x-k8s.io/cluster-name=${name}" -o yaml >&2
        fail "kubehenge cluster wait did not see ${name} ready"
    fi
    kubectl -n "${ns}" wait --for=condition=Available "cluster/${name}" --timeout=1s > /dev/null ||
        fail "kubehenge cluster wait said ${name} is ready, and it is not available"
else
    until_true 1200 "cluster ${name} available" available_or_failed
fi
if [ "${distribution}" != k3s ]; then
    webhook_retried kubectl -n "${ns}" patch "cluster/${name}" --type=json -p '[{"op": "add", "path": "/spec/topology/workers/machineDeployments/0/rollout",
        "value": {"strategy": {"type": "RollingUpdate", "rollingUpdate": {"maxSurge": 0, "maxUnavailable": 1}}}}]'
fi
kubectl -n "${ns}" get secret "${name}-kubeconfig" -o jsonpath='{.data.value}' | base64 -d > "${work}/workload"
case ${distribution} in
    k3s) check_release_mirror "${ns}" "${name}" kthreescontrolplanes ;;
    rke2) check_release_mirror "${ns}" "${name}" rke2controlplanes ;;
    *) ;;
esac
if [ "${by_command}" = true ]; then
    # shellcheck disable=SC2329 # until_true calls it.
    healthy() {
        health_status=0
        # shellcheck disable=SC2310 # polled; the command's status is the answer.
        kh health "${name}" > "${work}/health.txt" 2>&1 || health_status=$?
        seen=$(cat "${work}/health.txt")
        return "${health_status}"
    }
    until_true 600 "kubehenge cluster health calling ${name} healthy" healthy
    # shellcheck disable=SC2310 # the command's status is what is checked.
    wl wait --for=condition=Ready nodes --all --timeout=1s > /dev/null || fail "${name} is called healthy with a node not ready"
fi

# A CRD without the field makes the API server drop it, and capmox then picks any ISO storage,
# which the CI host's single one hides.
bootstrap_storage=${KUBEHENGE_E2E_BOOTSTRAP_STORAGE:-local}
step "every machine names the bootstrap storage for its cloud-init ISO"
kubectl -n "${ns}" get proxmoxmachines -l "cluster.x-k8s.io/cluster-name=${name}" -o json |
    jq -e --arg s "${bootstrap_storage}" '(.items | length > 0) and all(.items[]; .spec.cloudInitStorage == $s)' > /dev/null ||
    fail "a machine of ${name} does not name the bootstrap storage ${bootstrap_storage} as its cloud-init storage"

step "the cluster's own Proxmox VE pool, user and volume owner"
creds=$(kubectl -n "${ns}" get secret "${name}.proxmox-token" -o json | jq -c '.data | map_values(@base64d)')
owner=$(printf '%s' "${creds}" | jq -r .volumeOwner)
user=$(printf '%s' "${creds}" | jq -r '.tokenID | split("!")[0]')
pool=$(pve_get pools | jq -r --arg n "${ns}.${name}" '.data[] | select(.poolid | endswith("/" + $n)) | .poolid')
[ -n "${pool}" ] || fail "no pool for the cluster"
pool_uri=$(jq -rn --arg p "${pool}" '$p | @uri')
members=$(pve_get "pools?poolid=${pool_uri}" | jq -c '[.data[0].members[] | select(.type == "qemu")]')
printf '%s' "${members}" | jq -e --argjson o "${owner}" '[.[] | select(.vmid == $o and .status == "stopped")] | length == 1' > /dev/null ||
    fail "volume owner VM ${owner} is not a stopped VM in pool ${pool}"
member_count=$(printf '%s' "${members}" | jq length)
[ "${member_count}" = 3 ] || fail "pool ${pool} holds ${member_count} VMs, not two nodes and the volume owner"
token_auth="Authorization: PVEAPIToken=$(printf '%s' "${creds}" | jq -r '.tokenID + "=" + .tokenSecret')"
# shellcheck disable=SC2086 # curl_ca is empty or one option and its argument.
cluster_get() { curl -sS --fail ${curl_ca} -H "${token_auth}" "${KUBEHENGE_PROXMOX_URL}/api2/json/$1"; }
seen=$(cluster_get "cluster/resources?type=vm" | jq '[.data[].vmid] | sort')
expected=$(printf '%s' "${members}" | jq '[.[].vmid] | sort')
[ "${seen}" = "${expected}" ] || fail "the cluster's token sees VMs ${seen}, not its own ${expected}"
storage_permissions=$(cluster_get "access/permissions?path=/storage/${KUBEHENGE_E2E_STORAGE}")
printf '%s' "${storage_permissions}" | jq -e '[.data[] | has("Datastore.Allocate")] | any | not' > /dev/null ||
    fail "the cluster's token may delete any volume on ${KUBEHENGE_E2E_STORAGE}"

step "sign-in through the cluster's identity provider, tokens beside it"
check_sign_in

step "the cluster uses its pod and service ranges"
class_ranges=$(printf '%s' "${class_json}" | jq -c '.metadata.annotations |
    {pods: [.["kubehenge.dev/default-pods"]], services: [.["kubehenge.dev/default-services"]]}')
cluster_read() { cluster_json=$(kubectl -n "${ns}" get "cluster/${name}" -o json); }
until_true 120 "the cluster read for its ranges" cluster_read
ranges=$(printf '%s' "${cluster_json}" | jq -c --argjson class "${class_ranges}" '{
    pods: (.spec.clusterNetwork.pods.cidrBlocks // $class.pods),
    services: (.spec.clusterNetwork.services.cidrBlocks // $class.services)}')
outside() { python3 -c 'import ipaddress, json, sys
nets = [ipaddress.ip_network(n) for n in json.loads(sys.argv[1])]
print(" ".join(a for a in sys.argv[2:] if not any(ipaddress.ip_address(a) in n for n in nets)))' "$@"; }
until_true 600 "pods running with addresses" sh -c "[ -n \"\$(KUBECONFIG=${work}/workload kubectl get pods -A -o json | jq -r '.items[] | select(.spec.hostNetwork != true and .status.podIP != null) | .status.podIP')\" ]"
service_ip=$(wl -n default get service kubernetes -o jsonpath='{.spec.clusterIP}')
service_ranges=$(printf '%s' "${ranges}" | jq -c .services)
stray=$(outside "${service_ranges}" "${service_ip}")
[ -z "${stray}" ] || fail "the kubernetes Service's ${service_ip} is outside ${ranges}"
pod_ranges=$(printf '%s' "${ranges}" | jq -c .pods)
pod_ips=$(wl get pods -A -o json | jq -r '.items[] | select(.spec.hostNetwork != true and .status.podIP != null) | .status.podIP')
# shellcheck disable=SC2086 # one address per word
stray=$(outside "${pod_ranges}" ${pod_ips})
[ -z "${stray}" ] || fail "pods have addresses ${stray} outside ${ranges}"

step "nodes initialised by the Proxmox VE cloud controller manager"
until_true 900 "two nodes ready" sh -c "[ \"\$(KUBECONFIG=${work}/workload kubectl get nodes -o json | jq '[.items[] | select(any(.status.conditions[]; .type == \"Ready\" and .status == \"True\"))] | length')\" = 2 ]"
until_true 600 "nodes initialised" sh -c "KUBECONFIG=${work}/workload kubectl get nodes -o json | jq -e '[.items[] | .spec.taints // [] | .[] | select(.key == \"node.cloudprovider.kubernetes.io/uninitialized\")] | length == 0' >/dev/null"
step "control-plane nodes tainted once a worker has joined"
until_true 180 "control planes tainted" sh -c "KUBECONFIG=${work}/workload kubectl get nodes -l node-role.kubernetes.io/control-plane -o json | jq -e '.items | length > 0 and all(.spec.taints // [] | any(.key == \"node-role.kubernetes.io/control-plane\" and .effect == \"NoSchedule\"))' >/dev/null"
nodes=$(wl get nodes -o json)
printf '%s' "${nodes}" | jq -e '.items | all(.spec.providerID | startswith("proxmox://")) and all(.metadata.labels["topology.kubernetes.io/region"] != null and .metadata.labels["topology.kubernetes.io/zone"] != null)' > /dev/null ||
    fail "nodes lack provider IDs or topology labels"
printf '%s' "${nodes}" | jq -e '.items | all(any(.status.addresses[]; .type == "InternalIP"))' > /dev/null ||
    fail "nodes have no InternalIP"
wl get nodes -L topology.kubernetes.io/region,topology.kubernetes.io/zone

if [ "${distribution}" = talos ]; then
    talos_addresses() {
        kubectl -n "${ns}" get machines -l "cluster.x-k8s.io/cluster-name=${name}" -o json |
            jq -r '.items[] | [.status.addresses[]? | select(.type == "InternalIP") | .address][0] // empty'
    }
    machine_address() {
        kubectl -n "${ns}" get machine "$1" -o json | jq -r '[.status.addresses[]? | select(.type == "InternalIP") | .address][0] // empty'
    }
    talos_api() {
        talos_address=$1
        shift
        talosctl --talosconfig "${work}/talosconfig" --endpoints "${talos_address}" --nodes "${talos_address}" "$@"
    }
    talos_read() {
        read_address=$1
        shift
        for read_file in "$@"; do
            # shellcheck disable=SC2310 # its failure is returned.
            read_lines=$(talos_api "${read_address}" read "${read_file}") || return 1
            printf '%s\n' "${read_lines}" | sed "s|^|${read_file}:|"
        done
    }
    talos_cpu() {
        # shellcheck disable=SC2310 # its failure is returned.
        cpu_info=$(talos_api "$1" read /proc/cpuinfo) || return 1
        printf '%s\n' "${cpu_info}" | grep -m1 'model name'
        if printf '%s\n' "${cpu_info}" | grep -qw pcid; then echo 'pcid: yes'; else echo 'pcid: no'; fi
        # shellcheck disable=SC2310 # its failure is returned.
        cpu_flaws=$(talos_api "$1" list /sys/devices/system/cpu/vulnerabilities) || return 1
        cpu_files=$(printf '%s\n' "${cpu_flaws}" | awk 'NR > 1 && $2 != "." { print "/sys/devices/system/cpu/vulnerabilities/" $2 }')
        # shellcheck disable=SC2086 # one file per word
        talos_read "$1" ${cpu_files}
    }
    talos_release() {
        # shellcheck disable=SC2310 # its failure is returned.
        talos_version=$(talos_api "$1" version) || return 1
        printf '%s\n' "${talos_version}" | awk '/^Server:/ { server = 1 } server && $1 == "Tag:" { print $2 }'
    }
    machines_on_talos() {
        talos_machines=$(kubectl -n "${ns}" get machines -l "cluster.x-k8s.io/cluster-name=${name}" -o json) || return 1
        printf '%s' "${talos_machines}" | jq -e --arg os "Talos ($1)" '.items | length > 0 and all(.status.nodeInfo.osImage == $os and
            any(.status.conditions[]?; .type == "NodeReady" and .status == "True"))' > /dev/null
    }
    talos_annotation() {
        kubectl -n "${ns}" get "cluster/${name}" -o json | jq -r --arg a "kubehenge.dev/$1" '.metadata.annotations[$a] // ""'
    }
    trustd_dropped() {
        trustd_host=$1
        case ${trustd_host} in *:*) trustd_host="[${trustd_host}]" ;; *) ;; esac
        trustd_rc=0
        curl -s --connect-timeout 4 -o /dev/null "http://${trustd_host}:50001/" || trustd_rc=$?
        seen="curl exit ${trustd_rc}"
        [ "${trustd_rc}" -eq 28 ]
    }

    step "the nodes run Talos ${talos_from}, reached through Talos's API with the cluster's talosconfig behind the firewall"
    datacenter_firewall 1
    first_talos_address=$(talos_addresses | head -n 1)
    [ -n "${first_talos_address}" ] || fail "no machine has an address"
    until_true 120 "the firewall drops trustd's port from the runner" trustd_dropped "${first_talos_address}"
    talos_image=$(talos_annotation talos-image)
    [ "${talos_image}" = "${talos_from}" ] || fail "the cluster's machines boot Talos '${talos_image}', not ${talos_from}"
    # shellcheck disable=SC2310 # a failed read fails the step.
    machines_on_talos "${talos_from}" || fail "the machines' kubelets do not all report Talos ${talos_from}"
    talosconfig=$(kubectl -n "${ns}" get secret "${name}-talosconfig" -o jsonpath='{.data.talosconfig}')
    [ -n "${talosconfig}" ] || fail "the cluster has no talosconfig"
    (
        umask 077
        printf '%s' "${talosconfig}" | base64 -d > "${work}/talosconfig"
    )
    talos_info=$(talosctl --talosconfig "${work}/talosconfig" config info -o json) || fail "the talosconfig does not parse"
    printf '%s' "${talos_info}" | jq -e '.context != "" and any(.roles[]?; . == "os:admin")' > /dev/null ||
        fail "the talosconfig has no context, or no administrator's certificate: ${talos_info}"
    for address in $(talos_addresses); do
        # shellcheck disable=SC2310 # a node that does not answer fails the step.
        release=$(talos_release "${address}") || fail "the Talos API of ${address} does not answer with the talosconfig"
        [ "${release}" = "${talos_from}" ] || fail "the Talos API of ${address} reports '${release}', not ${talos_from}"
    done
    step "every node has the hypervisor's clock as /dev/ptp0, the last of its time sources"
    talos_synced() {
        # shellcheck disable=SC2310 # polled; a failed read is a no.
        seen=$(talos_api "$1" get timestatuses.v1alpha1.talos.dev -o json) || return 1
        printf '%s' "${seen}" | jq -e '.spec.synced' > /dev/null
    }
    for address in $(talos_addresses); do
        # shellcheck disable=SC2310 # a node without the device fails the step.
        clock=$(talos_api "${address}" read /sys/class/ptp/ptp0/clock_name) || fail "${address} has no /dev/ptp0"
        [ "${clock}" = "KVM virtual PTP" ] || fail "/dev/ptp0 on ${address} is '${clock}', not the hypervisor's clock"
        # shellcheck disable=SC2310 # a failed read fails the step.
        sources=$(talos_api "${address}" get timeserverstatuses.net.talos.dev -o json) || fail "${address} does not list its time sources"
        printf '%s' "${sources}" | jq -e '.spec.timeServers[-1] == "/dev/ptp0"' > /dev/null ||
            fail "${address} does not keep /dev/ptp0 as its last time source: ${sources}"
        until_true 60 "${address}'s clock synced" talos_synced "${address}"
    done
    datacenter_firewall "${datacenter_before}"
fi

step "every VM has Kubehenge's firewall rules for the serving ports, tcp/50000 on Talos alone"
vm_serving_ports() {
    pve_get "nodes/$1/qemu/$2/firewall/rules" |
        jq -c '[.data[] | select(.comment // "" | startswith("kubehenge:")) | "\(.proto // "")/\(.dport // .["icmp-type"] // .dest // .source)"]'
}
# shellcheck disable=SC2310 # polled; a failed read is the poll's answer.
serving_rules() {
    for pm in $(kubectl -n "${ns}" get proxmoxmachines -l "cluster.x-k8s.io/cluster-name=${name}" -o jsonpath='{.items[*].metadata.name}'); do
        pm_node=$(kubectl -n "${ns}" get proxmoxmachine "${pm}" -o jsonpath='{.status.proxmoxNode}')
        pm_vmid=$(kubectl -n "${ns}" get proxmoxmachine "${pm}" -o jsonpath='{.spec.virtualMachineID}')
        [ -n "${pm_node}" ] && [ -n "${pm_vmid}" ] || return 1
        rules=$(vm_serving_ports "${pm_node}" "${pm_vmid}") || return 1
        seen="${pm}: ${rules}"
        printf '%s' "${rules}" | jq -e --arg d "${distribution}" 'index("tcp/6443") and index("tcp/80") and index("tcp/443") and
            index("tcp/30000:32767") and index("udp/30000:32767") and index("icmp/echo-request") and
            index("ipv6-icmp/echo-request") and ((index("tcp/50000") != null) == ($d == "talos"))' > /dev/null || return 1
    done
    seen=
}
until_true 120 "every VM's serving-port rules" serving_rules

step "Kubehenge reports the cluster reconciled and its machines settled"
cluster_condition() {
    kubectl -n "${ns}" get "cluster/${name}" -o json |
        jq -e --arg t "$1" --arg s "$2" --arg r "$3" 'any(.status.conditions[]?; .type == $t and .status == $s and .reason == $r)' > /dev/null
}
until_true 300 "KubehengeReady True" cluster_condition KubehengeReady True Reconciled
until_true 600 "MachinesStalled False, settled" cluster_condition MachinesStalled False Settled
roll_stable=60 rolled_since=
cluster_rolled() {
    rolled_json=$(kubectl -n "${ns}" get "cluster/${name}" -o json) || return 1
    rolled_machines=$(kubectl -n "${ns}" get machines -l "cluster.x-k8s.io/cluster-name=${name}" -o json) || return 1
    rolled_nodes=$(KUBECONFIG="${work}/workload" kubectl get nodes -o json) || return 1
    odd_nodes=$(jq -rn --argjson m "${rolled_machines}" --argjson n "${rolled_nodes}" '
        ([$m.items[].status.nodeRef.name // empty]) as $named |
        ([$n.items[] | select(any(.status.conditions[]?; .type == "Ready" and .status == "True") | not) | .metadata.name] + ([$n.items[].metadata.name] - $named) + ($named - [$n.items[].metadata.name])) | unique | join(" ")')
    seen=$(printf '%s' "${rolled_json}" | jq -r --arg odd "${odd_nodes}" '
        ([.status.conditions[]? | select(.type | IN("RollingOut", "ScalingUp", "ScalingDown", "Remediating")) | select(.status == "True") | .type] | join(" ")) as $busy |
        "control plane \(.status.controlPlane.upToDateReplicas // 0)/\(.status.controlPlane.readyReplicas // 0)/\(.status.controlPlane.desiredReplicas // 0), workers \(.status.workers.upToDateReplicas // 0)/\(.status.workers.readyReplicas // 0)/\(.status.workers.desiredReplicas // 0) up to date/ready/desired; busy: \($busy)" + (if $odd == "" then "" else "; nodes not matching the machines or not Ready: \($odd)" end)')
    if printf '%s' "${rolled_json}" | jq -e '
        ([.status.conditions[]? | select(.type | IN("RollingOut", "ScalingUp", "ScalingDown", "Remediating")) | select(.status == "True")] | length == 0) and
        all(.status.controlPlane, .status.workers; (.desiredReplicas // 0) > 0 and .upToDateReplicas == .desiredReplicas and .readyReplicas == .desiredReplicas)' > /dev/null &&
        printf '%s' "${rolled_machines}" | jq -e '(.items | length > 0) and all(.items[]; any(.status.conditions[]?; .type == "Ready" and .status == "True"))' > /dev/null &&
        [ -z "${odd_nodes}" ]; then
        rolled_now=$(date +%s)
        [ -n "${rolled_since}" ] || rolled_since=${rolled_now}
        [ $((rolled_now - rolled_since)) -ge "${roll_stable}" ]
    else
        rolled_since=
        return 1
    fi
}
kubectl -n "${ns}" get "cluster/${name}" -o json |
    jq -r '.status.conditions[] | select(.type == "KubehengeReady" or .type == "MachinesStalled") | "\(.type) \(.status) \(.reason)"'

if [ -n "${KUBEHENGE_E2E_MANAGEMENT_DIR:-}" ]; then
    step "the management cluster runs the held-back providers, and every provider is ready"
    until_true 300 "every provider ready at its version" providers_ready
    # shellcheck disable=SC2086 # one provider per word
    check_providers_behind ${behind_names_lane}
    step "the management cluster upgraded to the tested set with ${ns}/${name} running"
    upgrade_management_to_tested "${KUBEHENGE_E2E_MANAGEMENT_DIR}"
    until_true 900 "every provider ready at its version" providers_ready
    # shellcheck disable=SC2086 # one provider per word
    check_providers_upgraded ${behind_names_lane}
    step "the cluster is reconciled after the management cluster's upgrade"
    until_true 300 "KubehengeReady True" cluster_condition KubehengeReady True Reconciled
    step "the cluster's machines rolled out to the upgraded providers' templates, and stable"
    until_true 1500 "nothing rolling out, every machine up to date and Ready for ${roll_stable}s" cluster_rolled
    until_true 600 "MachinesStalled False, settled" cluster_condition MachinesStalled False Settled
    echo "rolled out: ${seen}"
fi

step "every machine's boot log, read by the controller as the interface asks for it"
control_planes=$(kubectl -n "${ns}" get machines -l "cluster.x-k8s.io/cluster-name=${name},cluster.x-k8s.io/control-plane" -o jsonpath='{.items[*].metadata.name}')
workers=$(kubectl -n "${ns}" get machines -l "cluster.x-k8s.io/cluster-name=${name},!cluster.x-k8s.io/control-plane" -o jsonpath='{.items[*].metadata.name}')
if [ -z "${control_planes}" ] || [ -z "${workers}" ]; then
    fail "the cluster has control planes '${control_planes}' and workers '${workers}'"
fi
expected=
expect() {
    expected="${expected}$1	$2	$3
"
}
journal_line='\[[0-9]+\]: '
if [ "${distribution}" = talos ]; then
    for m in ${control_planes} ${workers}; do
        expect "${m}" "kernel messages" .
        for service in machined apid kubelet; do
            expect "${m}" "${service}" .
        done
    done
    for m in ${control_planes}; do
        expect "${m}" trustd .
        expect "${m}" etcd .
    done
else
    for m in ${control_planes} ${workers}; do
        expect "${m}" cloud-init-output.log '^Cloud-init v[.] '
        expect "${m}" "journal of cloud-init" "${journal_line}"
    done
    case "${distribution}" in
        kubeadm) server_unit=kubelet agent_unit=kubelet ;;
        rke2) server_unit=rke2-server agent_unit=rke2-agent ;;
        *) server_unit=k3s agent_unit=k3s-agent ;;
    esac
    for m in ${control_planes}; do
        expect "${m}" "journal of ${server_unit}" "${journal_line}"
    done
    for m in ${workers}; do
        expect "${m}" "journal of ${agent_unit}" "${journal_line}"
    done
    if [ "${distribution}" = kubeadm ]; then
        for m in ${control_planes} ${workers}; do
            expect "${m}" "journal of containerd" "${journal_line}"
        done
    fi
fi
boot_logs_hold_all() {
    # shellcheck disable=SC2086 # one Machine per word
    boot_log=$(boot_logs "${ns}" "${name}" ${control_planes} ${workers})
    printf '%s' "${expected}" | while IFS='	' read -r m log pattern; do
        # shellcheck disable=SC2310 # a log it lacks is the answer, not an error.
        boot_log_shows "${boot_log}" "${m}" "${log}" "${pattern}" || exit 1
    done
}
caught_up=$(($(date +%s) + 90))
# shellcheck disable=SC2310 # a copy that never catches up is reported below, log by log.
until boot_logs_hold_all; do
    now=$(date +%s)
    [ "${now}" -lt "${caught_up}" ] || break
    sleep 15
done
expect_boot_log() {
    # shellcheck disable=SC2310 # its failure is reported below.
    if boot_log_shows "${boot_log}" "$@"; then
        echo "$1: $2"
        return
    fi
    boot_log_summary "${boot_log}" "$1"
    if [ "${distribution}" != talos ]; then
        echo "SELinux's denials on $1:" >&2
        # shellcheck disable=SC2310 # what the node says is printed whether or not anything was denied.
        on_machines "$1" "journalctl -b -k -o cat --no-pager | grep -F 'avc:  denied'; ausearch -m AVC -ts boot 2> /dev/null" >&2 || true
        echo "The boot log's timer and service on $1:" >&2
        # shellcheck disable=SC2310 # printed whatever state the units are in.
        on_machines "$1" "date -u +%FT%TZ; ls -l --time-style=full-iso /var/log/kubehenge; systemctl status --no-pager --full kubehenge-boot-log.timer kubehenge-boot-log.service; systemctl list-timers --all --no-pager kubehenge-boot-log.timer; journalctl -b --no-pager -o short-iso-precise -u kubehenge-boot-log.service -u kubehenge-boot-log.timer | tail -n 60" >&2 || true
    fi
    fail "the boot log of $1 holds no $2 with a line matching '$3'"
}
while IFS='	' read -r m log pattern; do
    [ -z "${m}" ] || expect_boot_log "${m}" "${log}" "${pattern}"
done << EOF
${expected}
EOF

step "the cluster's support bundle: the Cluster, its boot logs, no Secret and no secret"
bundle=${work}/bundle.tar.gz
"${kubehenge}" diagnose "${name}" -n "${ns}" --kubeconfig "${KUBECONFIG}" --file "${bundle}"
mkdir "${work}/bundle"
tar -xzf "${bundle}" -C "${work}/bundle"
bundled=${work}/bundle/${ns}-${name}
cat "${bundled}/manifest.txt"
grep -qx 'kind: Cluster' "${bundled}/objects/cluster.x-k8s.io/Cluster/${name}.yaml" ||
    fail "the bundle holds no Cluster ${name}"
for m in ${control_planes} ${workers}; do
    grep -qF "${m}" "${bundled}/boot-logs.yaml" || fail "the bundle holds no boot log of ${m}"
done
[ ! -e "${bundled}/objects/core/Secret" ] || fail "the bundle holds Secrets in objects/core/Secret"
secret_objects=$(grep -rlx 'kind: Secret' "${bundled}" || true)
[ -z "${secret_objects}" ] || fail "the bundle holds Secrets in ${secret_objects}"
(
    umask 077
    {
        printf '%s\n' "${creds}" | jq -r .tokenSecret
        kubectl -n "${ns}" get secret "${name}-kubeconfig" -o jsonpath='{.data.value}' | base64 -d |
            sed -n 's/^ *\(client-key-data\|token\): *//p'
        # shellcheck disable=SC2310 # absent only reads, and its answer decides.
        if ! absent kubectl -n "${ns}" get secret "${name}-token"; then
            kubectl -n "${ns}" get secret "${name}-token" -o jsonpath='{.data.value}' | base64 -d
            echo
        fi
        if [ "${distribution}" = kubeadm ]; then
            kubectl -n "${ns}" get kubeadmconfigs -l "cluster.x-k8s.io/cluster-name=${name}" -o json |
                jq -r '.items[].spec.joinConfiguration.discovery.bootstrapToken.token // empty'
        fi
        if [ "${distribution}" = talos ]; then
            sed -n 's/^ *key: *//p' "${work}/talosconfig"
        fi
    } | grep -v '^$' > "${work}/known-secrets"
)
known=$(wc -l < "${work}/known-secrets")
[ "${known}" -ge 2 ] || fail "the test found only ${known} of the cluster's secrets to look for"
leaked=$(grep -rlF -f "${work}/known-secrets" "${bundled}" || true)
[ -z "${leaked}" ] || fail "the bundle holds one of the cluster's secrets in ${leaked}"
leaked=$(grep -rlE 'PRIVATE KEY-----|PVEAPIToken=[^[]' "${bundled}" || true)
[ -z "${leaked}" ] || fail "the bundle holds a private key or a Proxmox VE token in ${leaked}"
echo "none of the cluster's ${known} secrets the test knows is in the bundle"

step "Kubehenge's controller: its health check, and its metrics for those allowed them alone"
controller_pod=$(kubectl -n kubehenge-system get pods -l app.kubernetes.io/name=kubehenge-controller -o jsonpath='{.items[0].metadata.name}')
kubectl -n kubehenge-system port-forward "pod/${controller_pod}" 0:8081 > "${work}/health-forward.log" 2>&1 &
health_pid=$!
await_forward "${work}/health-forward.log" "${health_pid}"
health_port=${forward_port}
healthy() {
    answer=$(curl -sS --max-time 10 "http://127.0.0.1:${health_port}/healthz" 2> /dev/null) || return 1
    [ "${answer}" = ok ]
}
until_true 60 "the controller's /healthz answering ok" healthy
kill "${health_pid}"
health_pid=
kubectl -n kubehenge-system get secret kubehenge-extension-tls -o jsonpath='{.data.ca\.crt}' | base64 -d > "${work}/metrics-ca.crt"
kubectl -n kubehenge-system port-forward service/kubehenge-controller-metrics 0:8443 > "${work}/metrics-forward.log" 2>&1 &
metrics_pid=$!
await_forward "${work}/metrics-forward.log" "${metrics_pid}"
metrics_port=${forward_port}
metrics_host='kubehenge-controller-metrics.kubehenge-system.svc'
metrics_status() {
    curl -sS --max-time 30 -o "${work}/metrics" -w '%{http_code}' --cacert "${work}/metrics-ca.crt" \
        --resolve "${metrics_host}:${metrics_port}:127.0.0.1" "$@" "https://${metrics_host}:${metrics_port}/metrics"
}
# shellcheck disable=SC2310 # polled with set -e off, so a failed connection is only a retry.
metrics_reached() { metrics_status > /dev/null 2>&1; }
until_true 60 "the metrics endpoint reached" metrics_reached
answer=$(metrics_status)
[ "${answer}" = 401 ] || fail "the metrics endpoint answers ${answer} to a request without credentials, not 401"
reader=e2e-metrics-${suffix}
kubectl -n kubehenge-system create serviceaccount "${reader}" > /dev/null
reader_token=$(kubectl -n kubehenge-system create token "${reader}" --duration=10m)
answer=$(metrics_status -H "Authorization: Bearer ${reader_token}")
[ "${answer}" = 403 ] || fail "the metrics endpoint answers ${answer} to an account without kubehenge-metrics-reader, not 403"
kubectl create clusterrolebinding "${reader}" --clusterrole kubehenge-metrics-reader --serviceaccount "kubehenge-system:${reader}" > /dev/null
read_metrics() {
    # shellcheck disable=SC2310 # polled with set -e off, so a failed request is only a retry.
    answer=$(metrics_status -H "Authorization: Bearer ${reader_token}") || return 1
    [ "${answer}" = 200 ]
}
until_true 60 "the metrics endpoint answers kubehenge-metrics-reader" read_metrics
if ! grep -qE '^controller_runtime_reconcile_total\{controller="boot-logs",result="success"\} [1-9]' "${work}/metrics"; then
    grep '^controller_runtime_reconcile_total' "${work}/metrics" >&2 || true
    fail "the controller's metrics count no reconcile of boot logs"
fi
grep -E '^kubehenge_hook_duration_seconds_count\{hook="generate-patches"\} [1-9]' "${work}/metrics" ||
    fail "the controller's metrics time no call of its generate-patches hook"
kill "${metrics_pid}"
metrics_pid=
kubectl delete clusterrolebinding "${reader}" > /dev/null
kubectl -n kubehenge-system delete serviceaccount "${reader}" > /dev/null

cni=$(kubectl -n "${ns}" get "cluster/${name}" -o json | jq -r '.spec.topology.variables[] | select(.name == "cni") | .value')

if [ "${distribution}" != talos ] && [ "${cis}" = true ]; then
    step "the nodes pass the CIS Kubernetes Benchmark"
    cis_benchmark
fi

step "the cluster runs its CNI, which enforces network policies"
case ${cni} in
    cilium) wl -n kube-system rollout status daemonset/cilium --timeout=10m ;;
    calico) until_true 600 "calico-node" sh -c "KUBECONFIG=${work}/workload kubectl -n calico-system rollout status daemonset/calico-node --timeout=10s >/dev/null 2>&1" ;;
    canal) wl -n kube-system rollout status daemonset/rke2-canal --timeout=10m ;;
    flannel) [ "${distribution}" != talos ] || wl -n kube-system rollout status daemonset/kube-flannel --timeout=10m ;;
    *) fail "no check for CNI ${cni}" ;;
esac
case ${cni} in
    cilium | calico)
        nodes=$(wl get nodes -o json)
        printf '%s' "${nodes}" | jq -e '.items | all(.metadata.annotations | keys | any(startswith("flannel.alpha.coreos.com/")) | not)' > /dev/null ||
            fail "flannel runs beside ${cni}"
        ;;
    *) ;;
esac
agnhost_pod() {
    agnhost_overrides=$(printf '{"apiVersion":"v1","spec":{"securityContext":{"runAsNonRoot":true,"runAsUser":65532,"seccompProfile":{"type":"RuntimeDefault"}},"containers":[{"name":"%s","resources":{"requests":{"cpu":"10m","memory":"%sMi"},"limits":{"memory":"128Mi"}},"securityContext":{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]}}}]}}' "$2" "${agnhost_request_mib}")
    agnhost_namespace=$1 agnhost_name=$2
    shift 2
    wl -n "${agnhost_namespace}" run "${agnhost_name}" --image="${agnhost}" --override-type=strategic --overrides="${agnhost_overrides}" -- "$@"
}
agnhost_deployment() {
    agnhost_namespace=$1 agnhost_name=$2
    shift 2
    jq -n --arg name "${agnhost_name}" --arg image "${agnhost}" --arg request "${agnhost_request_mib}Mi" '$ARGS.positional as $args | {
        apiVersion: "apps/v1", kind: "Deployment", metadata: {name: $name},
        spec: {replicas: 1, selector: {matchLabels: {app: $name}}, template: {
            metadata: {labels: {app: $name}},
            spec: {hostname: $name,
                securityContext: {runAsNonRoot: true, runAsUser: 65532, seccompProfile: {type: "RuntimeDefault"}},
                containers: [{name: $name, image: $image, args: $args,
                    resources: {requests: {cpu: "10m", memory: $request}, limits: {memory: "128Mi"}},
                    securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: ["ALL"]}}}]}}}}' --args -- "$@" |
        wl -n "${agnhost_namespace}" apply -f -
}
new_namespace wl e2e-policy
agnhost_pod e2e-policy server netexec --http-port=8080
agnhost_pod e2e-policy client pause
wl -n e2e-policy wait --for=condition=Ready pod/server pod/client --timeout=5m
server_ip=$(wl -n e2e-policy get pod server -o jsonpath='{.status.podIP}')
connect() { KUBECONFIG=${work}/workload kubectl -n e2e-policy exec client -- /agnhost connect "${server_ip}:8080" --timeout=3s 2>&1; }
reaches() { connect > /dev/null; }
blocked() { connect | grep -qxE 'TIMEOUT|REFUSED'; }
until_true 120 "the client reaches the server" reaches
wl -n e2e-policy apply -f - << 'EOF'
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: deny-ingress
spec:
  podSelector: {}
  policyTypes: [Ingress]
EOF
until_true 120 "the policy blocks the client" blocked
# shellcheck disable=SC2310 # wl wraps one kubectl call, whose status is the one tested.
wl -n e2e-policy wait --for=condition=Ready pod/server --timeout=10s > /dev/null ||
    fail "the server stopped; the refusal was not the policy's"
wl delete namespace e2e-policy --wait=false

step "the health page's identities see a crash loop, and nothing they need not"
identity_kubeconfig() {
    identity_secret=$(kubectl -n "${ns}" get "secret/${name}-$1" -o json 2> /dev/null) || return 1
    (
        umask 077
        printf '%s' "${identity_secret}" | jq '{apiVersion: "v1", kind: "Config", "current-context": "c",
            clusters: [{name: "c", cluster: {server: (.data.server | @base64d), "certificate-authority-data": .data["ca.crt"]}}],
            users: [{name: "u", user: {token: (.data.token | @base64d)}}],
            contexts: [{name: "c", context: {cluster: "c", user: "u"}}]}' > "${work}/$1"
    )
}
until_true 300 "the health identities' tokens beside the cluster" identity_kubeconfig health
identity_kubeconfig health-logs
refused() {
    refused_identity=$1
    shift
    refused_answer=$(KUBECONFIG="${work}/${refused_identity}" kubectl auth can-i "$@" 2> /dev/null || true)
    [ "${refused_answer}" = no ] || fail "${refused_identity} may $*"
}
new_namespace wl e2e-health
agnhost_pod e2e-health crasher no-such-command
crash_seen() {
    crash_pod=$(KUBECONFIG="${work}/health" kubectl -n e2e-health get pod crasher -o json 2> /dev/null) || return 1
    printf '%s' "${crash_pod}" | jq -e '.status.containerStatuses[0].state.waiting.reason == "CrashLoopBackOff"' > /dev/null
}
until_true 300 "the health identity sees the pod crash-looping" crash_seen
printf '%s' "${crash_pod}" | jq -r '"crash-looping \(now - (.metadata.creationTimestamp | fromdate) | floor) s after the pod was made, after \(.status.containerStatuses[0].restartCount) restarts"'
wl -n e2e-health get events --sort-by=.lastTimestamp -o custom-columns=AT:.lastTimestamp,REASON:.reason,MESSAGE:.message --no-headers | cut -c1-200
health_ready=$(KUBECONFIG="${work}/health" kubectl get --raw /readyz) ||
    fail "the health identity cannot read the API server's readiness"
[ "${health_ready}" = ok ] || fail "the API server is not ready: ${health_ready}"
refused health get secrets -n kube-system
refused health get pods --subresource=log -n e2e-health
refused health create pods -n e2e-health
refused health delete nodes
refused health-logs list pods -n e2e-health
refused health-logs get secrets -n kube-system
crash_log=$(KUBECONFIG="${work}/health-logs" kubectl get --raw "/api/v1/namespaces/e2e-health/pods/crasher/log") ||
    fail "the logs identity cannot read the pod's log"
if [ -z "${crash_log}" ]; then
    crash_log=$(KUBECONFIG="${work}/health-logs" kubectl get --raw "/api/v1/namespaces/e2e-health/pods/crasher/log?previous=true") ||
        fail "the logs identity cannot read the pod's previous log"
fi
printf '%s' "${crash_log}" | grep -q no-such-command || fail "the pod's log does not tell why it stopped: ${crash_log}"
wl delete namespace e2e-health --wait=false

step "the shared Headlamp's sign-in identities, only for the interface's namespaces"
headlamp_namespaces=$(kubectl -n kubehenge-system get deployment/kubehenge-controller -o json |
    jq -r '[.spec.template.spec.containers[0].args[] | select(startswith("--headlamp-sign-in-namespaces=")) | split("=")[1] | split(",")[]] | join(" ")')
signed_in=
case " ${headlamp_namespaces} " in
    *" ${ns} "*) signed_in=yes ;;
    *) ;;
esac
if [ -n "${signed_in}" ]; then
    until_true 300 "the Headlamp issuer's token beside the cluster" identity_kubeconfig headlamp-issuer
    (
        umask 077
        KUBECONFIG="${work}/headlamp-issuer" kubectl -n kube-system create token kubehenge-headlamp --duration=10m > "${work}/headlamp-token" ||
            fail "the issuer cannot make the Headlamp account's token"
        KUBECONFIG="${work}/headlamp-issuer" kubectl config view --raw -o json |
            jq --rawfile t "${work}/headlamp-token" '.users[0].user.token = ($t | rtrimstr("\n"))' > "${work}/headlamp-admin"
    )
    admin_can=$(KUBECONFIG="${work}/headlamp-admin" kubectl auth can-i '*' '*' --all-namespaces || true)
    [ "${admin_can}" = yes ] || fail "the Headlamp account's token is not cluster-admin"
    refused headlamp-issuer get secrets -n kube-system
    refused headlamp-issuer list pods --all-namespaces
    refused headlamp-issuer create serviceaccounts/kubehenge-health --subresource=token -n kube-system
    refused headlamp-issuer create serviceaccounts/kubehenge-headlamp-issuer --subresource=token -n kube-system
    mounted=$(wl -n kube-system get serviceaccount kubehenge-headlamp -o jsonpath='{.automountServiceAccountToken}')
    [ "${mounted}" = false ] || fail "the Headlamp account's token is mounted into pods"
else
    found=$(wl -n kube-system get serviceaccount kubehenge-headlamp -o name --ignore-not-found)
    [ -z "${found}" ] ||
        fail "the Headlamp account is in a cluster outside the interface's namespaces (${headlamp_namespaces:-sign-in off})"
    found=$(kubectl -n "${ns}" get "secret/${name}-headlamp-issuer" -o name --ignore-not-found)
    [ -z "${found}" ] ||
        fail "the Headlamp issuer's token is beside a cluster outside the interface's namespaces"
fi

step "the ingress controller serves a host name on the API address and every node"
new_namespace wl e2e-ingress
agnhost_pod e2e-ingress web netexec --http-port=8080
wl -n e2e-ingress expose pod web --port=80 --target-port=8080
wl -n e2e-ingress create ingress web --rule='e2e.test/*=web:80'
wl -n e2e-ingress wait --for=condition=Ready pod/web --timeout=5m
served() {
    served_host=$1
    case ${served_host} in *:*) served_host="[${served_host}]" ;; *) ;; esac
    served_answer=$(curl -sS --max-time 5 -H "Host: ${2:-e2e.test}" "http://${served_host}/hostname" 2> /dev/null) || return 1
    [ "${served_answer}" = web ]
}
gateway_api_version=$(sed -n 's/^GATEWAY_API_TAG := //p' "$(dirname "$0")/../../Makefile")
gateway_api_objects=
for gateway_api_crd in backendtlspolicies gatewayclasses gateways grpcroutes httproutes listenersets referencegrants tcproutes tlsroutes udproutes; do
    gateway_api_objects="${gateway_api_objects} CustomResourceDefinition/${gateway_api_crd}.gateway.networking.k8s.io"
done
gateway_api_objects="${gateway_api_objects} ValidatingAdmissionPolicy/safe-upgrades.gateway.networking.k8s.io ValidatingAdmissionPolicyBinding/safe-upgrades.gateway.networking.k8s.io"
gateway_api_say() {
    [ "$1" = "${gateway_api_reason:-}" ] || printf 'the Gateway API: %s\n' "$1" >&2
    gateway_api_reason=$1
}
gateway_api_shipped() {
    # shellcheck disable=SC2310 # polled with set -e off, so a failed read is only a retry.
    gateway_api_revisions=$(wl get secret -A -l owner=helm -o json) || return 1
    printf '%s' "${gateway_api_revisions}" |
        jq -r '.items | group_by(.metadata.namespace + "/" + .metadata.labels.name) | map(max_by(.metadata.labels.version | tonumber)) | .[]
            | select(.metadata.labels.status == "deployed") | "\(.metadata.namespace)/\(.metadata.labels.name) \(.data.release)"' |
        while read -r gateway_api_release gateway_api_stored; do
            printf '%s' "${gateway_api_stored}" | base64 -d | base64 -d | gzip -dc | jq -r .manifest |
                awk -v release="${gateway_api_release}" '
                    function emit() {
                        if (kind != "" && name ~ /\.gateway\.networking\.k8s\.io$/) print release, kind, name, (version == "" ? "none" : version)
                    }
                    /^---/ { emit(); kind = ""; name = ""; version = ""; meta = 0; next }
                    /^kind:/ { kind = $2; meta = 0; next }
                    /^metadata:/ { meta = 1; next }
                    /^[^ #]/ { meta = 0 }
                    meta && /^  name:/ { name = $2; gsub(/"/, "", name) }
                    meta && /^    gateway\.networking\.k8s\.io\/bundle-version:/ { version = $2; gsub(/"/, "", version) }
                    END { emit() }' || exit 1
        done
}
gateway_api_held() {
    # shellcheck disable=SC2310 # polled with set -e off, so a failed read is only a retry.
    gateway_api_shipping=$(gateway_api_shipped) || return 1
    gateway_api_policy=kubehenge
    if [ -n "${gateway_api_chart}" ] || printf '%s\n' "${gateway_api_shipping}" | awk '$2 == "CustomResourceDefinition" { found = 1 } END { exit !found }'; then
        gateway_api_policy=
    fi
    for gateway_api_object in ${gateway_api_objects}; do
        gateway_api_kind=${gateway_api_object%%/*} gateway_api_name=${gateway_api_object#*/}
        # shellcheck disable=SC2310 # polled with set -e off, so a failed read is only a retry.
        gateway_api_has=$(wl get "${gateway_api_kind}" "${gateway_api_name}" -o json --ignore-not-found 2> /dev/null) || return 1
        gateway_api_holders=$(printf '%s\n' "${gateway_api_shipping}" | awk -v k="${gateway_api_kind}" -v n="${gateway_api_name}" '$2 == k && $3 == n')
        gateway_api_count=$(printf '%s' "${gateway_api_holders}" | grep -c . || true)
        if [ "${gateway_api_kind}" != CustomResourceDefinition ] && [ "${gateway_api_count}" = 0 ] && [ -z "${gateway_api_policy}" ]; then
            [ -z "${gateway_api_has}" ] || {
                gateway_api_say "${gateway_api_object} is there, shipped by no Helm release, beside CRDs that charts hold"
                return 1
            }
            continue
        fi
        [ -n "${gateway_api_has}" ] || {
            gateway_api_say "the cluster has no ${gateway_api_object}"
            return 1
        }
        gateway_api_named=$(printf '%s' "${gateway_api_has}" | jq -r '.metadata.annotations // {} | "\(.["meta.helm.sh/release-namespace"] // "")/\(.["meta.helm.sh/release-name"] // "")"')
        gateway_api_is=$(printf '%s' "${gateway_api_has}" | jq -r '.metadata.annotations["gateway.networking.k8s.io/bundle-version"] // "none"')
        case ${gateway_api_count} in
            0)
                gateway_api_oldest=$(printf '%s\n%s\n' "${gateway_api_is}" "${gateway_api_version}" | sort -V | head -n 1)
                [ "${gateway_api_is}" != none ] && [ "${gateway_api_oldest}" = "${gateway_api_version}" ] || {
                    gateway_api_say "${gateway_api_object} is of release ${gateway_api_is}, which no Helm release ships, not ${gateway_api_version} or newer"
                    return 1
                }
                ;;
            1)
                gateway_api_holder=${gateway_api_holders%% *} gateway_api_ships=${gateway_api_holders##* }
                [ "${gateway_api_named}" = "${gateway_api_holder}" ] || {
                    gateway_api_say "${gateway_api_object} is shipped by ${gateway_api_holder} but marked as ${gateway_api_named}'s"
                    return 1
                }
                [ "${gateway_api_is}" = "${gateway_api_ships}" ] || {
                    gateway_api_say "${gateway_api_object} is of release ${gateway_api_is}, where ${gateway_api_holder} ships ${gateway_api_ships}"
                    return 1
                }
                ;;
            *)
                gateway_api_releases=$(printf '%s\n' "${gateway_api_holders}" | cut -d ' ' -f 1 | tr '\n' ' ')
                gateway_api_say "${gateway_api_object} is shipped by more than one Helm release: ${gateway_api_releases}"
                return 1
                ;;
        esac
    done
}
case ${distribution} in
    rke2) gateway_api_chart=rke2-gateway-api-crd ;;
    k3s) gateway_api_chart=gateway-api-crd ;;
    *) gateway_api_chart= ;;
esac
gateway_api_chart_holds() {
    # shellcheck disable=SC2310 # polled with set -e off, so a failed read is only a retry.
    wl -n kube-system get helmchart "${gateway_api_chart}" > /dev/null 2>&1 || {
        gateway_api_say "the cluster has no HelmChart ${gateway_api_chart}"
        return 1
    }
    # shellcheck disable=SC2310 # polled with set -e off, so a failed read is only a retry.
    gateway_api_shipping=$(gateway_api_shipped) || return 1
    for gateway_api_object in ${gateway_api_objects}; do
        printf '%s\n' "${gateway_api_shipping}" | awk -v r="kube-system/${gateway_api_chart}" -v k="${gateway_api_object%%/*}" -v n="${gateway_api_object#*/}" \
            '$1 == r && $2 == k && $3 == n { found = 1 } END { exit !found }' || {
                # shellcheck disable=SC2310 # polled with set -e off, so a failed read only leaves the note empty.
                gateway_api_revisions=$(wl -n kube-system get secret -l "owner=helm,name=${gateway_api_chart}" -o json 2> /dev/null |
                    jq -r '[.items[].metadata.labels] | sort_by(.version | tonumber) | map("v\(.version) \(.status)") | join(", ")' 2> /dev/null) || gateway_api_revisions=
                gateway_api_say "the latest revision of ${gateway_api_chart} is not deployed, or does not ship ${gateway_api_object} (revisions: ${gateway_api_revisions:-none read})"
                return 1
            }
    done
}
gateway_api_chart_job() {
    printf '\n%s:\n' "helm-install-${gateway_api_chart}"
    # shellcheck disable=SC2310 # best effort: what can be read is printed, a failed read too.
    wl -n kube-system get job "helm-install-${gateway_api_chart}" -o yaml 2>&1 || true
    for job_pod in $(wl -n kube-system get pods -l "job-name=helm-install-${gateway_api_chart}" -o name 2> /dev/null); do
        printf '\n%s:\n' "${job_pod}"
        # shellcheck disable=SC2310 # best effort, as above.
        wl -n kube-system logs "${job_pod}" 2>&1 || true
        printf '\n%s, previous:\n' "${job_pod}"
        # shellcheck disable=SC2310 # a pod that never restarted has no previous log.
        wl -n kube-system logs "${job_pod}" --previous 2>&1 || true
    done
}
gateway_programmed() {
    wl -n kube-system get gateway traefik-gateway -o json 2> /dev/null |
        jq -e --arg ip "${endpoint}" 'any(.status.conditions[]?; .type == "Programmed" and .status == "True") and any(.status.addresses[]?; .value == $ip)' > /dev/null
}
node_addresses=$(wl get nodes -o jsonpath='{.items[*].status.addresses[?(@.type=="InternalIP")].address}')
if [ -n "${ip_families}" ]; then
    primary_addresses=
    for address in ${node_addresses}; do
        case ${address} in
            *:*) [ "${endpoint_family}" = IPv6 ] && primary_addresses="${primary_addresses} ${address}" ;;
            *) [ "${endpoint_family}" = IPv4 ] && primary_addresses="${primary_addresses} ${address}" ;;
        esac
    done
    node_addresses=${primary_addresses}
fi
for address in ${endpoint} ${node_addresses}; do
    until_true 300 "${address} serves the host name" served "${address}"
done

step "the Gateway API: Traefik's Gateway routes an HTTPRoute"
until_true 300 "the Gateway API's objects, each held once, by Kubehenge or a Helm release" gateway_api_held
until_true 300 "Traefik's Gateway is programmed, at the API address" gateway_programmed
wl -n e2e-ingress apply -f - << 'EOF'
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata:
  name: web
spec:
  parentRefs:
    - name: traefik-gateway
      namespace: kube-system
      sectionName: web
  hostnames: [gateway.e2e.test]
  rules:
    - backendRefs:
        - name: web
          port: 80
EOF
wl -n e2e-ingress wait --for=jsonpath='{.status.parents[0].conditions[?(@.type=="Accepted")].status}'=True httproute/web --timeout=2m
until_true 300 "the API address serves the route" served "${endpoint}" gateway.e2e.test
wl delete namespace e2e-ingress --wait=false

step "a Service of type LoadBalancer answers on an address from the cluster's range, with ${load_balancer}"
new_namespace wl e2e-lb
agnhost_pod e2e-lb web netexec --http-port=8080
wl -n e2e-lb expose pod web --type=LoadBalancer --port=8080 --target-port=8080
wl -n e2e-lb wait --for=condition=Ready pod/web --timeout=5m
# shellcheck disable=SC2310 # polled with set -e off, so a failed request is only a retry.
lb_ips() { lb_ip=$(wl -n e2e-lb get service web -o jsonpath='{.status.loadBalancer.ingress[*].ip}') && [ -n "${lb_ip}" ]; }
until_true 600 "the Service given an address" lb_ips
lb_ip=${lb_ip%% *}
in_range() { python3 -c 'import ipaddress, sys
a = ipaddress.ip_address(sys.argv[2])
def holds(e):
    if "-" in e:
        first, last = (ipaddress.ip_address(x.strip()) for x in e.split("-"))
        return first.version == a.version and first <= a <= last
    return a in ipaddress.ip_network(e.strip(), strict=False)
sys.exit(0 if any(holds(e) for e in sys.argv[1].split(",")) else 1)' "$@"; }
# shellcheck disable=SC2310 # the answer is the status.
in_range "${load_balancer_both}" "${lb_ip}" ||
    fail "the Service's ${lb_ip} is not from ${load_balancer_both}"
answers() {
    answers_host=$1
    case ${answers_host} in *:*) answers_host="[${answers_host}]" ;; *) ;; esac
    answer=$(curl -sS --max-time 5 "http://${answers_host}:8080/hostname" 2> /dev/null) || return 1
    [ "${answer}" = web ]
}
until_true 300 "${lb_ip} answers for the Service" answers "${lb_ip}"
if [ "${distribution}" = k3s ]; then
    servicelb=$(wl -n kube-system get daemonsets -l svccontroller.k3s.cattle.io/svcname -o name)
    [ -z "${servicelb}" ] || fail "k3s's servicelb runs beside the load balancer: ${servicelb}"
fi

if [ -n "${ip_families}" ]; then
    step "dual stack, ${ip_families} first: nodes, ranges, pods, Services and load balancers hold both families"
    family_list='map(if contains(":") then "IPv6" else "IPv4" end) | join(",")'
    # shellcheck disable=SC2016 # $f is jq's variable.
    family_order='map(if contains(":") then "IPv6" else "IPv4" end) | reduce .[] as $f ([]; if index($f) then . else . + [$f] end) | join(",")'
    family_set='map(if contains(":") then "IPv6" else "IPv4" end) | sort | join(",")'
    # shellcheck disable=SC2310 # polled with set -e off, so a failed read is only a retry.
    dual_nodes() {
        dual_bad=$(wl get nodes -o json | jq -r --arg f "${ip_families}" \
            '[.items[] | select(([.status.addresses[] | select(.type == "InternalIP") | .address] | '"${family_order}"') != $f) | .metadata.name] | join(" ")') || return 1
        seen="nodes whose InternalIPs are not ${ip_families}: ${dual_bad}"
        [ -z "${dual_bad}" ]
    }
    until_true 300 "every node has an InternalIP of each family, ${ip_families} first" dual_nodes
    dual_ranges() {
        dual_bad=$(kubectl -n "${ns}" get "cluster/${name}" -o json | jq -r --arg f "${ip_families}" \
            '[.spec.clusterNetwork | ((.pods.cidrBlocks // []), (.services.cidrBlocks // [])) | '"${family_list}"' | select(. != $f)] | join(" ")') || return 1
        seen="ranges not ${ip_families}: ${dual_bad}"
        [ -z "${dual_bad}" ]
    }
    until_true 120 "the Cluster's pod and service ranges hold one of each family, ${ip_families} first" dual_ranges
    new_namespace wl e2e-dual
    agnhost_pod e2e-dual web netexec --http-port=8080
    agnhost_pod e2e-dual client pause
    wl -n e2e-dual wait --for=condition=Ready pod/web pod/client --timeout=5m
    wl -n e2e-dual apply -f - << 'EOF'
apiVersion: v1
kind: Service
metadata:
  name: web
spec:
  ipFamilyPolicy: RequireDualStack
  selector:
    run: web
  ports:
    - port: 8080
      targetPort: 8080
---
apiVersion: v1
kind: Service
metadata:
  name: web-lb
spec:
  type: LoadBalancer
  ipFamilyPolicy: RequireDualStack
  selector:
    run: web
  ports:
    - port: 8080
      targetPort: 8080
EOF
    # shellcheck disable=SC2310 # polled with set -e off, so a failed read is only a retry.
    dual_has() {
        dual_found=$(wl -n e2e-dual get "$1" -o json | jq -r "$2 | ${3}") || return 1
        seen="${dual_found}"
        [ "${dual_found}" = "$4" ]
    }
    until_true 120 "the pod has an address of each family, ${ip_families} first" \
        dual_has pod/web '[.status.podIPs[]?.ip]' "${family_list}" "${ip_families}"
    until_true 120 "the Service has a ClusterIP of each family, ${ip_families} first" \
        dual_has service/web '[.spec.clusterIPs[]?]' "${family_list}" "${ip_families}"
    until_true 600 "the LoadBalancer Service has an external address of each family" \
        dual_has service/web-lb '[.status.loadBalancer.ingress[]?.ip]' "${family_set}" IPv4,IPv6
    for dual_ip in $(wl -n e2e-dual get service web-lb -o jsonpath='{.status.loadBalancer.ingress[*].ip}'); do
        # shellcheck disable=SC2310 # the answer is the status.
        in_range "${load_balancer_both}" "${dual_ip}" || fail "the Service's ${dual_ip} is not from ${load_balancer_both}"
    done
    dual_reaches() { wl -n e2e-dual exec client -- /agnhost connect "$1:8080" --timeout=3s > /dev/null 2>&1; }
    for dual_ip in $(wl -n e2e-dual get service web -o jsonpath='{.spec.clusterIPs[*]}'); do
        case ${dual_ip} in *:*) dual_target="[${dual_ip}]" ;; *) dual_target=${dual_ip} ;; esac
        until_true 120 "a pod reaches the Service's ClusterIP ${dual_ip}" dual_reaches "${dual_target}"
    done
    wl delete namespace e2e-dual --wait=false
fi

owned() {
    first_node=$(pve_get nodes | jq -r '.data[0].node')
    pve_get "nodes/${first_node}/storage/${1:-${KUBEHENGE_E2E_STORAGE}}/content?content=images&vmid=${owner}" | jq '.data | length'
}
volume_node_is() {
    kubectl -n "${ns}" get "cluster/${name}" -o json |
        jq -e --arg n "$1" '(.metadata.annotations["kubehenge.dev/volume-nodes"] // "") | split(",") | index($n) != null' > /dev/null
}
persistent_volume() {
    pv_storage=${2:-${KUBEHENGE_E2E_STORAGE}}
    wl apply -f - << EOF
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: e2e
  namespace: default
spec:
  ${1:+storageClassName: $1}
  accessModes: [ReadWriteOnce]
  resources:
    requests:
      storage: 1Gi
---
apiVersion: v1
kind: Pod
metadata:
  name: e2e
  namespace: default
spec:
  securityContext:
    runAsNonRoot: true
    runAsUser: 65532
    fsGroup: 65532
    seccompProfile:
      type: RuntimeDefault
  containers:
    - name: write
      # renovate: datasource=docker depName=registry.k8s.io/pause
      image: registry.k8s.io/pause:3.10.2@sha256:f548e0e8e3dc1896ca956272154dde3314e8cc4fde0a57577ee9fa1c63f5baf4
      resources:
        requests: {cpu: 10m, memory: 16Mi}
        limits: {memory: 64Mi}
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          drop: [ALL]
      volumeMounts:
        - name: data
          mountPath: /data
  volumes:
    - name: data
      persistentVolumeClaim:
        claimName: e2e
EOF
    wl -n default wait --for=condition=Ready pod/e2e --timeout=10m
    pv=$(wl -n default get pvc e2e -o jsonpath='{.spec.volumeName}')
    volume=$(wl get pv "${pv}" -o jsonpath='{.spec.csi.volumeHandle}')
    printf 'volume %s\n' "${volume}"
    storage_config=$(pve_get "storage/${pv_storage}")
    shared=$(printf '%s' "${storage_config}" | jq '.data.shared // 0')
    if [ "${shared}" = 0 ]; then
        zone=$(printf '%s' "${volume}" | cut -d/ -f2)
        until_true 120 "${zone} recorded as holding a volume" volume_node_is "${zone}"
        recorded=$(kubectl -n "${ns}" get "cluster/${name}" -o json)
        without=$(printf '%s' "${recorded}" | jq -r '.status.conditions[]? | select(.type == "VolumesWithoutWorker") | .message')
        [ -z "${without}" ] || fail "the volume's node has no worker: ${without}"
    fi
    owned_volumes=$(owned "${pv_storage}")
    [ "${owned_volumes}" -ge 1 ] || fail "no volume owned by the volume owner VM ${owner}"
    wl -n default delete pod/e2e pvc/e2e --wait --timeout=5m
    until_true 600 "volume deleted" none_of pv
    owned_volumes=$(owned "${pv_storage}")
    [ "${owned_volumes}" = 0 ] || fail "the volume is still on ${pv_storage}"
}

step "a persistent volume from the Proxmox VE CSI plugin"
persistent_volume

set_variable() {
    until_true 120 "cluster/${name} read" read_cluster "${name}"
    vars=$(printf '%s' "${cluster_json}" |
        jq -c --arg n "$1" --argjson v "$2" '[.spec.topology.variables[] | select(.name != $n)] + [{name: $n, value: $v}]')
    webhook_retried kubectl -n "${ns}" patch "cluster/${name}" --type=merge -p "{\"spec\":{\"topology\":{\"variables\":${vars}}}}"
}

if [ -n "${KUBEHENGE_E2E_LOCAL_STORAGE:-}" ]; then
    step "an extra StorageClass on ${KUBEHENGE_E2E_LOCAL_STORAGE}, added and removed again"
    set_variable storageClasses "[{\"name\":\"extra\",\"storage\":\"${KUBEHENGE_E2E_LOCAL_STORAGE}\"}]"
    until_true 900 "the StorageClass extra" wl get storageclass extra
    persistent_volume extra "${KUBEHENGE_E2E_LOCAL_STORAGE}"
    set_variable storageClasses '[]'
    until_true 900 "the StorageClass extra gone" none_of storageclasses --field-selector=metadata.name=extra
fi

if [ "${KUBEHENGE_E2E_VOLUME_SNAPSHOTS:-}" = 1 ]; then
    csi_controller_is() {
        # shellcheck disable=SC2310 # polled; a failed read is a no.
        deployments=$(wl -n kube-system get deployments -o json) || return 1
        printf '%s' "${deployments}" | jq -e --argjson snap "$1" '
            [.items[] | select(any(.spec.template.spec.volumes[]?; .name == "cloud-config" and .secret.items[0].key == "csi.yaml"))] |
            length == 1 and all(
                ([.spec.template.spec.volumes[] | select(.name == "cloud-config") | .secret.secretName][0] == "kubehenge-proxmox-proxied") and
                (any(.spec.template.spec.containers[]; .name == "csi-snapshotter") == $snap) and
                any(.spec.template.spec.initContainers[]?; .name == "kubehenge-csi-proxy" and .restartPolicy == "Always" and
                    (.image | test("@sha256:[0-9a-f]{64}$")) and
                    ([.args[]?] | index("--copies=\($snap)") != null and index("--find-copies=\($snap)") != null)) and
                (.status.observedGeneration // 0) >= .metadata.generation and
                (.status.updatedReplicas // 0) == .spec.replicas and (.status.readyReplicas // 0) == .spec.replicas and
                (.status.replicas // 0) == .spec.replicas)' > /dev/null
    }
    proxied() {
        # shellcheck disable=SC2310 # polled; a failed read is a no.
        config=$(wl -n kube-system get secret kubehenge-proxmox-proxied -o jsonpath='{.data.csi\.yaml}' 2> /dev/null) || return 1
        decoded=$(printf '%s' "${config}" | base64 -d)
        printf '%s\n' "${decoded}" | grep -qx -- '- insecure: false' &&
            printf '%s\n' "${decoded}" | grep -qx '  url: http://127.0.0.1:8006/api2/json' &&
            printf '%s\n' "${decoded}" | grep -q '^  token_id: ' &&
            ! printf '%s\n' "${decoded}" | grep -qE 'root@pam|username|password'
    }
    csi_controller_pod() {
        wl -n kube-system get pods -o json | jq -er '
            [.items[] | select(.status.phase == "Running" and any(.spec.initContainers[]?; .name == "kubehenge-csi-proxy"))] |
            first | .metadata.name'
    }
    copied() {
        # shellcheck disable=SC2310 # polled; a failed read is a no.
        pod=$(csi_controller_pod) || return 1
        # shellcheck disable=SC2310 # polled; a failed read is a no.
        log=$(wl -n kube-system logs "pod/${pod}" -c kubehenge-csi-proxy --tail=-1 2> /dev/null) || return 1
        printf '%s\n' "${log}" | jq -Rsce --arg part "$1" --argjson n "$2" '
            [split("\n")[] | fromjson? | select(.msg == "copied a volume" and (.volume | contains($part)))] | length >= $n' > /dev/null
    }
    holder_vms() {
        # shellcheck disable=SC2310 # polled; a failed read is a no.
        all=$(pve_get "pools?poolid=${pool_uri}") || return 1
        printf '%s' "${all}" | jq -ce --argjson o "${owner}" '
            [.data[0].members[] | select(.type == "qemu")] as $vms |
            ([$vms[] | select(.vmid == $o) | .name][0] | sub("-volumes$"; "-copies")) as $h |
            [$vms[] | select(.name == $h and .vmid != $o) | {vmid, node, status}]'
    }
    holders_ready() {
        # shellcheck disable=SC2310 # polled; a failed read is a no.
        vms=$(holder_vms) || return 1
        printf '%s' "${vms}" | jq -e 'length > 0 and all(.status == "stopped")' > /dev/null
    }
    no_holders() {
        # shellcheck disable=SC2310 # polled; a failed read is a no.
        vms=$(holder_vms) && [ "${vms}" = '[]' ]
    }
    held() {
        # shellcheck disable=SC2310 # a failed read fails the caller.
        vms=$(holder_vms) || return 1
        for vm in $(printf '%s' "${vms}" | jq -r '.[] | "\(.node)/\(.vmid)"'); do
            # shellcheck disable=SC2310 # a failed read fails the caller.
            config=$(pve_get "nodes/${vm%/*}/qemu/${vm#*/}/config") || return 1
            printf '%s' "${config}" | jq -r '.data | to_entries[] | select(.key | test("^(unused|scsi)[0-9]+$")) | .value | split(",")[0]' ||
                return 1
        done
    }
    holds() {
        # shellcheck disable=SC2310 # polled; a failed read is a no.
        volumes=$(held) || return 1
        count=$(printf '%s' "${volumes}" | grep -c .) || true
        [ "${count}" = "$1" ]
    }
    holds_not() {
        # shellcheck disable=SC2310 # polled; a failed read is a no.
        volumes=$(held) || return 1
        ! printf '%s\n' "${volumes}" | grep -qxF "$1"
    }
    not_found() {
        # shellcheck disable=SC2310 # the request failing is the answer looked for.
        if answer=$(wl get "$@" 2>&1); then
            return 1
        fi
        case ${answer} in
            *NotFound* | *"not found"*) ;;
            *) return 1 ;;
        esac
    }
    snapshot_ready() {
        # shellcheck disable=SC2310 # polled; a failed read is a no.
        ready=$(wl -n default get volumesnapshot e2e -o jsonpath='{.status.readyToUse}') && [ "${ready}" = true ]
    }
    no_owned_volumes() {
        # shellcheck disable=SC2310 # polled; a failed read is a no.
        volumes=$(owned) && [ "${volumes}" = 0 ]
    }
    data_pod() {
        wl apply -f - << EOF
apiVersion: v1
kind: Pod
metadata:
  name: $1
  namespace: default
spec:
  restartPolicy: Never
  securityContext:
    runAsNonRoot: true
    runAsUser: 65532
    fsGroup: 65532
    seccompProfile:
      type: RuntimeDefault
  containers:
    - name: data
      image: ${agnhost}
      command: [sh, -ec, "$3"]
      resources:
        requests: {cpu: 10m, memory: 32Mi}
        limits: {memory: 256Mi}
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          drop: [ALL]
      volumeMounts:
        - name: data
          mountPath: /data
  volumes:
    - name: data
      persistentVolumeClaim:
        claimName: $2
EOF
        # shellcheck disable=SC2310 # a pod that did not succeed fails the step, with its last lines.
        if ! wl -n default wait --for=jsonpath='{.status.phase}'=Succeeded "pod/$1" --timeout=10m; then
            last=$(wl -n default logs "pod/$1" 2>&1 | tail -n 5) || true
            fail "pod $1 did not succeed: ${last}"
        fi
    }

    step "volume snapshots, with the copies made with the cluster's own token"
    set_variable csi '{"volumeSnapshots":true}'
    until_true 300 "the CSI plugin's configuration through the proxy, with the cluster's token" proxied
    until_true 900 "the CSI plugin's controller with the snapshot sidecar and the copy proxy" csi_controller_is true
    until_true 300 "the copies' namespace" wl get namespace kubehenge-volume-copies
    until_true 300 "the cluster's holder VMs, stopped" holders_ready
    # shellcheck disable=SC2310 # a failed read fails the test with the reason.
    cluster_get "access/permissions?path=/vms/${owner}" | jq -e '[.data[] | has("VM.Clone")] | any' > /dev/null ||
        fail "the cluster's token cannot copy its own volumes"
    until_true 600 "the VolumeSnapshotClass" wl get volumesnapshotclass proxmox
    if [ "${distribution}" != rke2 ]; then
        wl -n kube-system rollout status deployment -l app.kubernetes.io/name=snapshot-controller --timeout=5m
    fi
    wl apply -f - << 'EOF'
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: e2e-source
  namespace: default
spec:
  accessModes: [ReadWriteOnce]
  resources:
    requests:
      storage: 1Gi
EOF
    data_pod e2e-write e2e-source 'head -c 67108864 /dev/urandom > /data/blob; cd /data; sha256sum blob > sum; sync'
    wl -n default delete pod/e2e-write --wait --timeout=5m
    wl apply -f - << 'EOF'
apiVersion: snapshot.storage.k8s.io/v1
kind: VolumeSnapshot
metadata:
  name: e2e
  namespace: default
spec:
  volumeSnapshotClassName: proxmox
  source:
    persistentVolumeClaimName: e2e-source
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: e2e-restored
  namespace: default
spec:
  accessModes: [ReadWriteOnce]
  dataSource:
    apiGroup: snapshot.storage.k8s.io
    kind: VolumeSnapshot
    name: e2e
  resources:
    requests:
      storage: 1Gi
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: e2e-clone
  namespace: default
spec:
  accessModes: [ReadWriteOnce]
  dataSource:
    kind: PersistentVolumeClaim
    name: e2e-source
  resources:
    requests:
      storage: 1Gi
EOF
    until_true 900 "the volume snapshot ready to use" snapshot_ready
    data_pod e2e-check e2e-restored 'cd /data; sha256sum -c sum'
    data_pod e2e-clone-check e2e-clone 'cd /data; sha256sum -c sum'
    until_true 120 "the proxy's log of the snapshot's copy" copied -snapshot- 1
    until_true 120 "the proxy's log of the restore's and the clone's copies" copied -pvc- 2
    until_true 120 "the three copies on the holder VMs" holds 3
    # shellcheck disable=SC2310 # a failed read fails the test with the reason.
    snapshot_copy=$(wl -n kubehenge-volume-copies get configmaps -l kubehenge.dev/volume-copy -o json |
        jq -er '[.items[].data | select(.state == "done" and (.volume | contains("-snapshot-"))) | .copy] | if length == 1 then .[0] else error("not one snapshot copy") end') ||
        fail "no record of the snapshot's copy"

    step "a copy of a volume that is not the cluster's refused"
    copy_node=$(kubectl -n "${ns}" get proxmoxmachines -o jsonpath='{.items[0].status.proxmoxNode}')
    copy_vmid=$(kubectl -n "${ns}" get proxmoxmachines -o jsonpath='{.items[0].spec.virtualMachineID}')
    # shellcheck disable=SC2310 # a failed read fails the test with the reason.
    proxy_pod=$(csi_controller_pod) || fail "no CSI plugin controller with the proxy"
    wl -n kube-system port-forward "pod/${proxy_pod}" 0:8006 > "${work}/proxy-forward.log" 2>&1 &
    forward=$!
    await_forward "${work}/proxy-forward.log" "${forward}"
    proxy_port=${forward_port}
    proxy_answers() { curl -s -o /dev/null "http://127.0.0.1:${proxy_port}/api2/json/version"; }
    until_true 60 "the proxy reached through a port-forward" proxy_answers
    refusal=$(curl -s -w '\n%{http_code}' -H "${token_auth}" -X POST \
        --data-urlencode "target=vm-${owner}-e2e-foreign" \
        "http://127.0.0.1:${proxy_port}/api2/json/nodes/${copy_node}/storage/${KUBEHENGE_E2E_STORAGE}/content/vm-${copy_vmid}-disk-0") || true
    kill "${forward}" 2> /dev/null || true
    refusal_status=$(printf '%s\n' "${refusal}" | tail -n 1)
    if [ "${refusal_status}" != 403 ] || ! printf '%s\n' "${refusal}" | grep -q "is not one of the cluster's own"; then
        fail "the proxy did not refuse a copy of a node VM's disk: ${refusal}"
    fi
    refusal_recorded() {
        # shellcheck disable=SC2310 # polled; a failed read is a no.
        events=$(wl -n kube-system get events --field-selector reason=VolumeCopyFailed -o name) && [ -n "${events}" ]
    }
    until_true 60 "the refusal recorded as an event" refusal_recorded
    records=$(wl -n kubehenge-volume-copies get configmaps -l kubehenge.dev/volume-copy -o name | wc -l)
    [ "${records}" = 3 ] || fail "the refused copy left a record: ${records} records, not the three copies'"
    # shellcheck disable=SC2310 # a failed check fails the test with the reason.
    holds 3 || fail "the refused copy left a volume on the holder VMs"

    step "a deleted snapshot's copy deleted from its holder VM"
    wl -n default delete volumesnapshot/e2e --wait --timeout=5m
    until_true 600 "the snapshot's content deleted" none_of volumesnapshotcontents
    until_true 300 "the snapshot's copy ${snapshot_copy} gone from the holder VMs" holds_not "${snapshot_copy}"
    # shellcheck disable=SC2310 # a failed check fails the test with the reason.
    holds 2 || fail "deleting the snapshot took more than its copy from the holder VMs"
    wl -n default delete pod/e2e-check pod/e2e-clone-check pvc/e2e-restored pvc/e2e-clone pvc/e2e-source --wait --timeout=5m
    until_true 600 "the volumes deleted" none_of pv
    until_true 600 "no volume left on ${KUBEHENGE_E2E_STORAGE}" no_owned_volumes
    until_true 300 "no copy left on the holder VMs" holds 0
    until_true 300 "the copies' records deleted" none_of -n kubehenge-volume-copies configmaps -l kubehenge.dev/volume-copy

    step "the CSI plugin reaching Proxmox VE through the proxy directly, without volume snapshots"
    set_variable csi '{"volumeSnapshots":false}'
    until_true 900 "the CSI plugin's controller without the snapshot sidecar, with the proxy reaching Proxmox VE directly" csi_controller_is false
    until_true 300 "the CSI plugin's configuration through the proxy" proxied
    until_true 300 "the proxy's Role deleted" not_found -n kube-system role kubehenge-csi-proxy
    until_true 300 "the copies' namespace deleted" not_found namespace kubehenge-volume-copies
    until_true 300 "the empty holder VMs removed" no_holders
    until_true 600 "the VolumeSnapshotClass removed" not_found volumesnapshotclass proxmox
    until_true 600 "the snapshot controller removed" none_of -n kube-system deployments -l app.kubernetes.io/name=snapshot-controller
    persistent_volume
fi

if [ "${KUBEHENGE_E2E_HA_GROUPS:-}" = 1 ]; then
    audit_is() {
        # shellcheck disable=SC2310 # polled; a failed read is a no.
        perms=$(cluster_get "access/permissions?path=/") || return 1
        printf '%s' "${perms}" | jq -e --argjson want "$1" '([.data[] | has("Sys.Audit")] | any) == $want' > /dev/null
    }
    labelled() {
        wl get nodes -o json | jq -e --arg l "group.topology.proxmox.sinextra.dev/${ha_rule}" \
            '.items | length > 0 and all(.metadata.labels | has($l))' > /dev/null
    }
    ha_guest_exists() { pve_get "nodes/${ha_node}/qemu/${ha_vmid}/status/current" > /dev/null 2>&1; }

    step "nodes labelled with their HA rule, with Sys.Audit on / for the cluster's token by default"
    ccm=$(kubectl -n "${ns}" get "cluster/${name}" -o json) || fail "cannot read cluster ${name}"
    ccm=$(printf '%s' "${ccm}" | jq -c '.spec.topology.variables[] | select(.name == "ccm") | .value')
    [ "${ccm}" = '{"haGroups":true}' ] ||
        fail "the class defaulted the cluster's ccm variable to ${ccm:-nothing}, not the HA group labels"
    until_true 300 "the cluster's token to hold Sys.Audit on /" audit_is true
    ha_node=$(pve_get nodes | jq -r '[.data[] | select(.status == "online") | .node][0]')
    ha_nodes=$(pve_get nodes | jq -r '[.data[] | select(.status == "online") | .node] | join(",")')
    ha_rule=${name}-labels
    ha_vmid=$(pve_get cluster/nextid | jq -r .data)
    pve_post "nodes/${ha_node}/qemu" --data-urlencode "vmid=${ha_vmid}" --data-urlencode "name=${ha_rule}" \
        --data-urlencode memory=64
    until_true 120 "guest ${ha_vmid}" ha_guest_exists
    pve_post cluster/ha/resources --data-urlencode "sid=vm:${ha_vmid}" --data-urlencode state=ignored
    pve_post cluster/ha/rules --data-urlencode type=node-affinity --data-urlencode "rule=${ha_rule}" \
        --data-urlencode "resources=vm:${ha_vmid}" --data-urlencode "nodes=${ha_nodes}"
    until_true 900 "every node labelled with HA rule ${ha_rule}" labelled
    wl get nodes -L "group.topology.proxmox.sinextra.dev/${ha_rule}"

    step "the cluster's token without Sys.Audit on / once switched off, and with it again once on"
    set_variable ccm '{"haGroups":false}'
    until_true 300 "the cluster's token to lose Sys.Audit on /" audit_is false
    set_variable ccm '{"haGroups":true}'
    until_true 300 "the cluster's token to hold Sys.Audit on / again" audit_is true
    remove_ha_rule
fi

lease_times() {
    wl get leases -A -l '!apiserver.kubernetes.io/identity' -o json |
        jq -c '[.items[] | select(.metadata.namespace != "kube-node-lease") |
            {key: "\(.metadata.namespace)/\(.metadata.name)", value: (.spec.renewTime // "")}] | from_entries'
}

measured "memory with the CNI alone" pod_memory "${work}/workload"

if [ "${restores_etcd}" = true ]; then
    step "an S3 store for the backups and etcd snapshots"
    if [ "${part}" = etcd ]; then
        s3_store "${class_json}" -H 'x-amz-bucket-object-lock-enabled: true'
        lock='<ObjectLockConfiguration><ObjectLockEnabled>Enabled</ObjectLockEnabled><Rule><DefaultRetention><Mode>COMPLIANCE</Mode><Days>1</Days></DefaultRetention></Rule></ObjectLockConfiguration>'
        s3 -X PUT -H "Content-MD5: $(printf '%s' "${lock}" | openssl md5 -binary | base64)" --data-binary "${lock}" \
            "${s3_endpoint}/${bucket}?object-lock="
    else
        s3_store "${class_json}"
    fi
    prefix=$(target_folder "${name}" velero)
    backup_credential "${name}"

    step "etcd snapshots: one taken into the S3 store, encrypted, and read back"
    etcd_marker=$(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')
    wl -n default create configmap e2e-before-snapshot --from-literal=marker="${etcd_marker}"
    etcd_schedule="0 $((($(date -u +%-H) + 12) % 24)) * * *"
    set_variable etcdSnapshots "{\"enabled\":true,\"target\":\"${KUBEHENGE_E2E_BACKUP_TARGET}\",\"keep\":2,\"schedule\":\"${etcd_schedule}\"}"
    now=$(date -u +%Y-%m-%dT%H:%M:%SZ)
    webhook_retried kubectl -n "${ns}" annotate cluster "${name}" --overwrite \
        "kubehenge.dev/etcd-snapshot-requested={\"by\":\"e2e\",\"at\":\"${now}\"}"
    snapshot_taken() {
        # shellcheck disable=SC2310 # polled with set -e off, so a failed request is only a retry.
        cluster_json=$(kubectl -n "${ns}" get cluster "${name}" -o json) || return 1
        if printf '%s' "${cluster_json}" | jq -e '.metadata.annotations["kubehenge.dev/etcd-snapshot-requested"]' > /dev/null; then
            return 1
        fi
        if ! printf '%s' "${cluster_json}" |
            jq -e '.status.conditions[]? | select(.type == "EtcdSnapshotSucceeded" and .status == "True")' > /dev/null; then
            printf '%s' "${cluster_json}" | jq '.status.conditions[]? | select(.type == "EtcdSnapshotSucceeded")' >&2
            kubectl -n kubehenge-system logs deployment/kubehenge-controller --tail=100 >&2
            fail "the etcd snapshot was not taken"
        fi
    }
    until_true 900 "an etcd snapshot taken" snapshot_taken
    snapshot=$(kubectl -n "${ns}" get cluster "${name}" -o json | jq -c '.metadata.annotations["kubehenge.dev/etcd-snapshot"] | fromjson')
    snapshot_name=$(printf '%s' "${snapshot}" | jq -r .name)
    etcd_prefix=$(target_folder "${name}" etcd)
    keys=$(s3 "${s3_endpoint}/${bucket}?list-type=2&max-keys=1000&prefix=${etcd_prefix}/" | grep -o '<Key>[^<]*</Key>' | sed 's/<[^>]*>//g' | sort)
    expected_keys=$(printf '%s/%s\n' "${etcd_prefix}" "${snapshot_name}" "${etcd_prefix}" "${snapshot_name}.json" | sort)
    [ "${keys}" = "${expected_keys}" ] ||
        fail "the store's etcd snapshots are not the one taken with its record: ${keys}"
    record_sum=$(s3 "${s3_endpoint}/${bucket}/${etcd_prefix}/${snapshot_name}.json" | jq -r .sha256)
    s3 -o "${work}/snapshot.db.age" "${s3_endpoint}/${bucket}/${etcd_prefix}/${snapshot_name}"
    header=$(head -c 21 "${work}/snapshot.db.age")
    [ "${header}" = age-encryption.org/v1 ] || fail "the etcd snapshot in the store is not encrypted with age"
    grep -r -q -F "${etcd_marker}" "${work}/s3-data" && fail "the store keeps the etcd snapshot unencrypted"
    kubectl -n "${ns}" get secret "${name}-backup-keys" -o jsonpath='{.data.etcd-snapshot-identity}' | base64 -d > "${work}/etcd-identity"
    "${kubehenge}" etcd-snapshot decrypt --identity "${work}/etcd-identity" "${work}/snapshot.db.age" "${work}/snapshot.db"
    sum=$(sha256sum "${work}/snapshot.db" | cut -d ' ' -f 1)
    taken_sum=$(printf '%s' "${snapshot}" | jq -r .sha256)
    [ "${sum}" = "${taken_sum}" ] || fail "the decrypted snapshot does not have the SHA-256 it was taken with"
    [ "${sum}" = "${record_sum}" ] || fail "the snapshot's record in the store holds SHA-256 ${record_sum}, not the snapshot's ${sum}"
    "$(dirname "$0")/../../scripts/fetch.sh" \
        "https://github.com/etcd-io/etcd/releases/download/${ETCD_VERSION}/etcd-${ETCD_VERSION}-linux-amd64.tar.gz" "${work}/etcd.tar.gz"
    printf '%s  %s\n' "${ETCD_SHA256}" "${work}/etcd.tar.gz" | sha256sum -c - > /dev/null ||
        fail "etcd's download does not have its SHA-256"
    tar -xzf "${work}/etcd.tar.gz" -C "${work}" --strip-components=1 "etcd-${ETCD_VERSION}-linux-amd64/etcdutl"
    status=$("${work}/etcdutl" snapshot status "${work}/snapshot.db" -w json) || fail "etcdutl cannot read the snapshot"
    if [ "${distribution}" = talos ]; then
        printf '%s' "${snapshot}" | jq -e 'has("revision") | not' > /dev/null ||
            fail "the snapshot records a revision Talos never told: ${snapshot}"
    else
        db_revision=$(printf '%s' "${status}" | jq .revision)
        taken_revision=$(printf '%s' "${snapshot}" | jq '.revision // 0')
        [ "${taken_revision}" -gt 0 ] || fail "no revision was recorded for the snapshot: ${snapshot}"
        [ "${db_revision}" -ge "${taken_revision}" ] ||
            fail "the snapshot is older than the revision recorded for it: ${status}"
    fi
    grep -a -q -F "${etcd_marker}" "${work}/snapshot.db" || fail "the snapshot does not hold the ConfigMap made before it"

    etcd_restore_requested() {
        held_from=$(date +%s)
        held_since=$(date -u -d "@$((held_from - 60))" +%Y-%m-%dT%H:%M:%SZ)
        held_leases=$(lease_times | jq -c --arg since "${held_since}" '[to_entries[] | select(.value > $since) | .key]')
        now=$(date -u +%Y-%m-%dT%H:%M:%SZ)
        webhook_retried kubectl -n "${ns}" annotate cluster "${name}" \
            "kubehenge.dev/etcd-restore={\"snapshot\":\"${snapshot_name}\",\"target\":\"${KUBEHENGE_E2E_BACKUP_TARGET}\",\"by\":\"e2e\",\"at\":\"${now}\"}"
    }
    if [ "${distribution}" = talos ]; then
        step "etcd restored from the snapshot through the Talos API, the control planes wiped and joining it again"
    else
        step "etcd restored from the snapshot through the guest agent"
    fi
    control_planes=$(kubectl -n "${ns}" get machines -l cluster.x-k8s.io/control-plane -o jsonpath='{.items[*].metadata.name}')
    wl -n default delete configmap e2e-before-snapshot
    after_marker=$(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')
    wl -n default create configmap e2e-after-snapshot --from-literal=marker="${after_marker}"
    etcd_restore_requested
    etcd_restored() {
        # shellcheck disable=SC2310 # polled with set -e off, so a failed request is only a retry.
        cluster_json=$(kubectl -n "${ns}" get cluster "${name}" -o json) || return 1
        restore=$(printf '%s' "${cluster_json}" | jq -c '.metadata.annotations["kubehenge.dev/etcd-restore-status"] // "{}" | fromjson')
        case $(printf '%s' "${restore}" | jq -r '.phase // ""') in
            Succeeded) ;;
            Failed)
                kubectl -n kubehenge-system logs deployment/kubehenge-controller --tail=100 >&2
                fail "the etcd restore failed: ${restore}"
                ;;
            *) return 1 ;;
        esac
        printf '%s' "${cluster_json}" | jq -e '(.metadata.annotations["kubehenge.dev/etcd-restore"] | not) and (.spec.paused // false | not)' > /dev/null
    }
    until_true 2400 "etcd restored" etcd_restored
    until_true 1200 "cluster ${name} available after the restore" available_or_failed
    until_true 600 "nodes Ready after the restore" wl wait --for=condition=Ready nodes --all --timeout=10s
    until_true 300 "the ConfigMap made before the snapshot back" wl -n default get configmap e2e-before-snapshot
    # shellcheck disable=SC2310 # absent's answer is what is checked.
    absent wl -n default get configmap e2e-after-snapshot || fail "a ConfigMap made after the snapshot outlived the restore"
    wl -n default delete configmap e2e-before-snapshot
    restored_revision=$(wl -n default create configmap e2e-after-restore -o jsonpath='{.metadata.resourceVersion}')
    wl -n default delete configmap e2e-after-restore
    [ "${restored_revision}" -gt 1000000000 ] || fail "etcd's revision did not move on with the restore: ${restored_revision}"
    before_name=$(printf '%s' "${restore}" | jq -r '.before // ""')
    [ -n "${before_name}" ] || fail "the restore took no snapshot of etcd as it was first: ${restore}"
    keys=$(s3 "${s3_endpoint}/${bucket}?list-type=2&max-keys=1000&prefix=${etcd_prefix}/" | grep -o '<Key>[^<]*</Key>' | sed 's/<[^>]*>//g' | sort)
    expected_keys=$(printf '%s/%s\n' "${etcd_prefix}" "${snapshot_name}" "${etcd_prefix}" "${snapshot_name}.json" \
        "${etcd_prefix}" "${before_name}" "${etcd_prefix}" "${before_name}.json" | sort)
    [ "${keys}" = "${expected_keys}" ] ||
        fail "the store's etcd snapshots after the restore are not the one restored and the one of etcd as it was: ${keys}"
    s3 -o "${work}/before.db.age" "${s3_endpoint}/${bucket}/${etcd_prefix}/${before_name}"
    header=$(head -c 21 "${work}/before.db.age")
    [ "${header}" = age-encryption.org/v1 ] || fail "the snapshot of etcd as it was is not encrypted with age"
    grep -r -q -F "${after_marker}" "${work}/s3-data" && fail "the store keeps the snapshot of etcd as it was unencrypted"
    "${kubehenge}" etcd-snapshot decrypt --identity "${work}/etcd-identity" "${work}/before.db.age" "${work}/before.db"
    grep -a -q -F "${after_marker}" "${work}/before.db" ||
        fail "the snapshot of etcd as it was does not hold the ConfigMap made before the restore"
    if [ "${distribution}" = talos ]; then
        restored_control_planes=$(kubectl -n "${ns}" get machines -l cluster.x-k8s.io/control-plane -o jsonpath='{.items[*].metadata.name}')
        [ "${restored_control_planes}" = "${control_planes}" ] ||
            fail "the restore replaced control planes: ${control_planes} became ${restored_control_planes}"
        first_control_plane=$(machine_address "${control_planes%% *}")
        etcd_rejoined() {
            # shellcheck disable=SC2310 # polled with set -e off, so a failed request is only a retry.
            members=$(talos_api "${first_control_plane}" etcd members) || return 1
            voting=$(printf '%s\n' "${members}" | awk 'NR > 1 && $NF == "false" { n++ } END { print n + 0 }')
            wanted=$(printf '%s' "${control_planes}" | wc -w)
            [ "${voting}" -eq "${wanted}" ]
        }
        until_true 900 "every control plane a member of the restored etcd" etcd_rejoined
    fi

    if [ "${part}" = etcd ]; then
        step "etcd snapshots: the oldest pruned in a bucket whose object lock keeps it"
        now=$(date -u +%Y-%m-%dT%H:%M:%SZ)
        webhook_retried kubectl -n "${ns}" annotate cluster "${name}" --overwrite \
            "kubehenge.dev/etcd-snapshot-requested={\"by\":\"e2e\",\"at\":\"${now}\"}"
        until_true 900 "a third etcd snapshot taken" snapshot_taken
        cluster_json=$(kubectl -n "${ns}" get cluster "${name}" -o json)
        third_name=$(printf '%s' "${cluster_json}" | jq -r '.metadata.annotations["kubehenge.dev/etcd-snapshot"] | fromjson | .name')
        printf '%s' "${cluster_json}" |
            jq -e '.status.conditions[] | select(.type == "EtcdSnapshotSucceeded") | .message | contains("Deleting the oldest failed") | not' > /dev/null ||
            fail "pruning the locked bucket was reported as failed: ${cluster_json}"
        keys=$(s3 "${s3_endpoint}/${bucket}?list-type=2&max-keys=1000&prefix=${etcd_prefix}/" | grep -o '<Key>[^<]*</Key>' | sed 's/<[^>]*>//g' | sort)
        expected_keys=$(printf '%s/%s\n' "${etcd_prefix}" "${third_name}" "${etcd_prefix}" "${third_name}.json" \
            "${etcd_prefix}" "${before_name}" "${etcd_prefix}" "${before_name}.json" | sort)
        [ "${keys}" = "${expected_keys}" ] || fail "the store's etcd snapshots are not the newest two: ${keys}"
        s3 -o "${work}/versions.xml" "${s3_endpoint}/${bucket}?prefix=${etcd_prefix}/${snapshot_name}&versions="
        version=$(python3 -I -c 'import sys, xml.etree.ElementTree as ET
found = {}
for e in ET.parse(sys.argv[1]).getroot():
    f = {c.tag.split("}")[-1]: c.text for c in e}
    if f.get("Key") == sys.argv[2]:
        found[e.tag.split("}")[-1]] = f.get("VersionId")
print(found["Version"] if "DeleteMarker" in found else "")' "${work}/versions.xml" "${etcd_prefix}/${snapshot_name}")
        [ -n "${version}" ] || fail "the pruned snapshot has no delete marker: $(cat "${work}/versions.xml")"
        pruned="${s3_endpoint}/${bucket}/${etcd_prefix}/${snapshot_name}?versionId=${version}"
        s3 -o "${work}/pruned.db.age" "${pruned}"
        cmp -s "${work}/snapshot.db.age" "${work}/pruned.db.age" || fail "the pruned snapshot's version is not the one restored"
        # shellcheck disable=SC2310 # the refusal is what is checked.
        status=$(s3 -o /dev/null -w '%{http_code}' -X DELETE "${pruned}" || true)
        [ "${status}" = 403 ] || fail "the store answered ${status} to deleting a locked version"
    fi

    # shellcheck disable=SC2310 # on only matches a word, nothing in it can fail.
    if on backups; then . "$(dirname "$0")/command-backups.sh"; fi

    step "etcd snapshots: one taken onto the management cluster's backup volume"
    set_variable etcdSnapshots "{\"enabled\":true,\"keep\":2,\"schedule\":\"${etcd_schedule}\"}"
    until_true 1500 "nothing rolling out, every machine up to date and Ready for ${roll_stable}s" cluster_rolled
    volume_marker=$(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')
    wl -n default create configmap e2e-before-volume-snapshot --from-literal=marker="${volume_marker}"
    now=$(date -u +%Y-%m-%dT%H:%M:%SZ)
    webhook_retried kubectl -n "${ns}" annotate cluster "${name}" --overwrite \
        "kubehenge.dev/etcd-snapshot-requested={\"by\":\"e2e\",\"at\":\"${now}\"}"
    until_true 900 "an etcd snapshot taken onto the backup volume" snapshot_taken
    volume_snapshot=$(kubectl -n "${ns}" get cluster "${name}" -o json |
        jq -r '.metadata.annotations["kubehenge.dev/etcd-snapshot"] | fromjson | .name')
    [ "${volume_snapshot}" != "${snapshot_name}" ] || fail "no new snapshot was taken onto the backup volume"
    kubectl -n "${ns}" get cluster "${name}" -o json |
        jq -e '.spec.topology.variables[] | select(.name == "etcdSnapshots") | .value | (.target // "") == ""' > /dev/null ||
        fail "the cluster's etcdSnapshots name a target, not the backup volume"

    wl -n default delete configmap e2e-before-volume-snapshot
    lost_marker=$(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')
    wl -n default create configmap e2e-after-volume-snapshot --from-literal=marker="${lost_marker}"
    control_planes=$(kubectl -n "${ns}" get machines -l cluster.x-k8s.io/control-plane -o jsonpath='{.items[*].metadata.name}')
    control_plane_count=$(printf '%s' "${control_planes}" | wc -w)
    if [ "${distribution}" != talos ] && [ "${control_plane_count}" -ge 3 ]; then
        step "etcd's quorum lost on purpose, then restored from the backup volume"
        for machine in ${control_planes#* }; do
            on_machines "${machine}" "iptables -I INPUT -p tcp --dport 2380 -j DROP && iptables -I OUTPUT -p tcp --dport 2380 -j DROP" > /dev/null
        done
        api_down() {
            # shellcheck disable=SC2310 # polled with set -e off, and an answer is what is checked.
            if wl get --raw /readyz > /dev/null 2>&1; then
                return 1
            fi
        }
        until_true 600 "the cluster's API server down without its quorum" api_down
    else
        step "etcd restored from the backup volume"
    fi
    now=$(date -u +%Y-%m-%dT%H:%M:%SZ)
    webhook_retried kubectl -n "${ns}" annotate cluster "${name}" --overwrite \
        "kubehenge.dev/etcd-restore={\"snapshot\":\"${volume_snapshot}\",\"by\":\"e2e\",\"at\":\"${now}\"}"
    until_true 2400 "etcd restored from the backup volume" etcd_restored
    if [ "${distribution}" = talos ]; then
        until_true 900 "every control plane a member of the etcd restored from the volume" etcd_rejoined
    fi
    until_true 1200 "cluster ${name} available after the restore from the volume" available_or_failed
    until_true 600 "nodes Ready after the restore" wl wait --for=condition=Ready nodes --all --timeout=10s
    until_true 300 "the ConfigMap made before the volume snapshot back" wl -n default get configmap e2e-before-volume-snapshot
    # shellcheck disable=SC2310 # absent's answer is what is checked.
    absent wl -n default get configmap e2e-after-volume-snapshot ||
        fail "a ConfigMap made after the volume snapshot outlived the restore"
    wl -n default delete configmap e2e-before-volume-snapshot
    until_true 120 "the pod that received the snapshot gone after the restore" \
        none_of -n kube-system pods -l app.kubernetes.io/name=kubehenge-restore
fi

case ${part}-${distribution} in
    all-rke2 | all-k3s | lifecycle-rke2 | lifecycle-k3s | etcd-rke2 | etcd-k3s)
        step "${distribution}'s own etcd snapshots uploaded to the same store, and switched off"
        servers=$(kubectl -n "${ns}" get machines -l cluster.x-k8s.io/control-plane -o jsonpath='{.items[*].metadata.name}')
        servers_replaced() {
            kubectl -n "${ns}" get machines -l cluster.x-k8s.io/control-plane -o json |
                jq -e --arg old " ${servers} " '(.items | length > 0) and all(.items[]; .metadata.name as $name |
                    .status.phase == "Running" and (($old | contains(" " + $name + " ")) | not))' > /dev/null
        }
        set_variable etcdSnapshots "{\"enabled\":true,\"target\":\"${KUBEHENGE_E2E_BACKUP_TARGET}\",\"keep\":2,\"schedule\":\"${etcd_schedule}\",\"distributionUpload\":true}"
        until_true 300 "the upload's Secret in kube-system" wl -n kube-system get secret kubehenge-etcd-s3
        upload_secret=$(wl -n kube-system get secret kubehenge-etcd-s3 -o json)
        printf '%s' "${upload_secret}" | jq -e '.type == "etcd.k3s.cattle.io/s3-config-secret" and
            (.data["etcd-s3-skip-ssl-verify"] | @base64d) == "false" and (.data["etcd-s3-insecure"] | @base64d) == "false" and
            (.data["etcd-s3-endpoint-ca"] | @base64d | length > 0)' > /dev/null ||
            fail "the upload's Secret does not verify the store's certificate"
        until_true 1800 "the control planes replaced for the upload" servers_replaced
        kubectl -n "${ns}" wait --for=condition=Available "cluster/${name}" --timeout=20m
        upload_prefix=$(target_folder "${name}" "${distribution}-etcd")
        servers=$(kubectl -n "${ns}" get machines -l cluster.x-k8s.io/control-plane -o jsonpath='{.items[*].metadata.name}')
        # shellcheck disable=SC2310 # a failed save fails the test with the reason.
        on_machines "${servers%% *}" "PATH=\$PATH:/usr/local/bin:/opt/rke2/bin ${distribution} etcd-snapshot save --name e2e-upload" > /dev/null ||
            fail "${distribution} could not take a snapshot of its own"
        uploaded() {
            # shellcheck disable=SC2310 # polled with set -e off, so a failed request is only a retry.
            listing=$(s3 "${s3_endpoint}/${bucket}?list-type=2&max-keys=1000&prefix=${upload_prefix}/") || return 1
            printf '%s' "${listing}" | grep -q "<Key>${upload_prefix}/e2e-upload"
        }
        until_true 300 "${distribution}'s snapshot in the store" uploaded
        servers=$(kubectl -n "${ns}" get machines -l cluster.x-k8s.io/control-plane -o jsonpath='{.items[*].metadata.name}')
        set_variable etcdSnapshots "{\"enabled\":false,\"target\":\"${KUBEHENGE_E2E_BACKUP_TARGET}\"}"
        until_true 1800 "the control planes replaced without the upload" servers_replaced
        kubectl -n "${ns}" wait --for=condition=Available "cluster/${name}" --timeout=20m
        until_true 300 "the upload's Secret gone" absent wl -n kube-system get secret kubehenge-etcd-s3
        ;;
    *) set_variable etcdSnapshots "{\"enabled\":false,\"target\":\"${KUBEHENGE_E2E_BACKUP_TARGET}\"}" ;;
esac

restarts() {
    restarts_nodes=$(wl get nodes -o jsonpath='{.items[*].metadata.name}')
    wl get pods -A -o json |
        jq -c --arg skip "${1:-}" --arg nodes "${restarts_nodes}" '($skip | split(" ") | map(select(. != ""))) as $skip |
            ($nodes | split(" ")) as $nodes |
            [.items[] | select(.spec.nodeName as $n | ($skip | index([$n]) | not) and ($nodes | index([$n]) != null)) |
            {key: "\(.metadata.namespace)/\(.metadata.name)", value: ([.status.containerStatuses[]?.restartCount] | add // 0)}] | from_entries'
}
case ${class} in
    kubehenge-rke2) server_unit=rke2-server ;;
    kubehenge-k3s) server_unit=k3s ;;
    kubehenge-talos) server_unit= ;;
    *) server_unit=kubelet ;;
esac
server_restarts() {
    # shellcheck disable=SC2310 # its failure is returned.
    counts=$(on_machines "${servers}" "systemctl show -p NRestarts --value ${server_unit}") || return 1
    printf '%s\n' "${counts}" | awk '{ n += $1 } END { print n + 0 }'
}
restart_baseline() {
    servers=$(kubectl -n "${ns}" get machines -l cluster.x-k8s.io/control-plane -o jsonpath='{.items[*].metadata.name}')
    baseline_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)
    nodes_before=" $(wl get nodes -o jsonpath='{.items[*].metadata.name}') "
    pods_before=$(restarts)
    if [ -n "${server_unit}" ]; then
        # shellcheck disable=SC2310 # a failed count fails the step.
        servers_before=$(server_restarts) || fail "cannot read ${server_unit}'s restarts on the control planes"
    fi
}
found_restarts() {
    if [ "${KUBEHENGE_E2E_RESTARTS:-fail}" = report ]; then
        echo "not failing, on a host that starves its guests: $*"
    else
        fail "$*"
    fi
}
restarts_since() {
    if [ -n "${server_unit}" ]; then
        # shellcheck disable=SC2310 # a failed count fails the step.
        servers_after=$(server_restarts) || fail "cannot read ${server_unit}'s restarts on the control planes"
        [ "${servers_after}" = "${servers_before}" ] ||
            found_restarts "${server_unit} restarted $((servers_after - servers_before)) times on the control planes $1"
    fi
    for rebooted_node in ${2:-}; do
        case ${nodes_before} in
            *" ${rebooted_node} "*) fail "node ${rebooted_node}, there before, rebooted $1" ;;
            *) echo "leaving out the pods of ${rebooted_node}, made since and rebooted as expected" ;;
        esac
    done
    pods_after=$(restarts "${2:-}")
    restarted=$(jq -rn --argjson b "${pods_before}" --argjson a "${pods_after}" '$a | to_entries[] | select(.value > ($b[.key] // 0)) | "\(.key) \(.value - ($b[.key] // 0))"')
    [ -n "${restarted}" ] || return 0
    echo "the restarted containers' last ends:"
    wl get pods -A -o json | jq -r --arg skip "${2:-}" '($skip | split(" ") | map(select(. != ""))) as $skip |
        .items[] | select(.spec.nodeName as $n | $skip | index([$n]) | not) | .metadata as $m | .status.containerStatuses[]? |
        select(.restartCount > 0) | .lastState.terminated // {} |
        "\($m.namespace)/\($m.name): \(.reason // "?") exit \(.exitCode // "?") at \(.finishedAt // "?")"'
    : > "${work}/lease-lost"
    : > "${work}/other-restarts"
    wl get pods -A -o json | jq -r --arg skip "${2:-}" '($skip | split(" ") | map(select(. != ""))) as $skip |
        .items[] | select(.spec.nodeName as $n | $skip | index([$n]) | not) | .metadata as $m | .spec.nodeName as $node |
        .status.containerStatuses[]? | select(.restartCount > 0) | "\($m.namespace) \($m.name) \(.name) \($node)"' |
        while read -r rns rpod rcontainer rnode; do
            echo "restarted: ${rns}/${rpod} container ${rcontainer} on ${rnode}; its events:"
            # shellcheck disable=SC2310 # diagnostics only: a failed read must not end the lane.
            wl -n "${rns}" get events --field-selector "involvedObject.name=${rpod}" --sort-by=.lastTimestamp \
                -o custom-columns=LAST:.lastTimestamp,TYPE:.type,REASON:.reason,COUNT:.count,MESSAGE:.message 2>&1 | tail -n 15 || true
            echo "its previous log's last lines:"
            # shellcheck disable=SC2310 # as above
            previous_log=$(wl -n "${rns}" logs "${rpod}" -c "${rcontainer}" --previous --tail=15 2>&1) || true
            echo "${previous_log}"
            if printf '%s\n' "${previous_log}" | grep -qE 'Failed to renew lease|leader election lost|Stopped leading|update conflict: Node\('; then
                echo "${rns}/${rpod} container ${rcontainer} restarted after losing its leader lease or a write to its Node, and is not counted"
                echo "${rns}/${rpod}" >> "${work}/lease-lost"
            else
                echo "${rns}/${rpod}" >> "${work}/other-restarts"
            fi
        done
    restarted=$(printf '%s\n' "${restarted}" | awk -v lease="${work}/lease-lost" -v other="${work}/other-restarts" '
        BEGIN { while ((getline l < lease) > 0) lost[l]; while ((getline o < other) > 0) kept[o] }
        !(($1 in lost) && !($1 in kept))')
    for m in $(kubectl -n "${ns}" get machines -o jsonpath='{.items[*].metadata.name}'); do
        echo "pressure on ${m}:"
        if [ "${distribution}" = talos ]; then
            pressure_address=$(machine_address "${m}")
            # shellcheck disable=SC2310 # a node that cannot be read is said so, not fatal here.
            talos_read "${pressure_address}" /proc/pressure/cpu /proc/pressure/memory /proc/pressure/io ||
                echo "  cannot read it"
            # Talos's OOM controller ends a container with exit 137 and no OOMKilled reason, and says
            # so only in the node's kernel log: the cgroup of the pod it killed and when.
            echo "the OOM controller's kills on ${m}:"
            # shellcheck disable=SC2310 # diagnostics only: a failed read must not end the lane.
            talos_api "${pressure_address}" dmesg 2>&1 | grep -E 'OOMController|OOM controller' | tail -n 10 || true
        else
            # shellcheck disable=SC2310 # a node that cannot be read is said so, not fatal here.
            on_machines "${m}" "grep -H . /proc/pressure/cpu /proc/pressure/memory /proc/pressure/io" ||
                echo "  cannot read it"
        fi
    done
    [ -z "${restarted}" ] || found_restarts "containers restarted $1 (pod, restarts): ${restarted}"
}

if [ "${restores_etcd}" = true ]; then
    leases_at=$(lease_times)
    leases_renewed() {
        # shellcheck disable=SC2310 # polled with set -e off, so a failed request is only a retry.
        times=$(lease_times) || return 1
        printf '%s' "${times}" | jq -e --argjson held "${held_leases}" --argjson at "${leases_at}" \
            '. as $now | all($held[]; ($now[.] // "") > ($at[.] // ""))' > /dev/null
    }
    until_true 300 "the components' Leases renewed after the restore" leases_renewed
fi

# shellcheck disable=SC2310 # on only reads a list.
if [ -n "${addons}" ]; then
    restart_baseline
    measured "memory before the add-ons" pod_memory "${work}/workload"
    measured "CPU requested before the add-ons" pod_cpu "${work}/workload"
    echo "the CPU a control plane sees:"
    if [ "${distribution}" = talos ]; then
        cpu_address=$(machine_address "${servers%% *}")
        # shellcheck disable=SC2310 # a node that cannot be read is said so, not fatal here.
        talos_cpu "${cpu_address}" || echo "  cannot read it"
    else
        # shellcheck disable=SC2310 # a node that cannot be read is said so, not fatal here.
        on_machines "${servers%% *}" "grep -m1 'model name' /proc/cpuinfo; grep -qw pcid /proc/cpuinfo && echo 'pcid: yes' || echo 'pcid: no'; grep -H . /sys/devices/system/cpu/vulnerabilities/*" ||
            echo "  cannot read it"
    fi

    if on headlamp; then
        step "Headlamp switched on"
        set_variable headlamp '{"enabled":true}'
        until_true 600 "Headlamp installed" sh -c "KUBECONFIG=${work}/workload kubectl -n headlamp get deployment/headlamp >/dev/null 2>&1"
        wl -n headlamp rollout status deployment/headlamp --timeout=10m
        headlamp_page() {
            wl get --raw /api/v1/namespaces/headlamp/services/http:headlamp:80/proxy/ 2> /dev/null | grep -q -i '<html'
        }
        until_true 60 "Headlamp answers through the API server" headlamp_page
        # shellcheck disable=SC2310 # can-i exits non-zero for its answer no, which the comparison reads.
        can_list=$(wl auth can-i list pods --all-namespaces --as=system:serviceaccount:headlamp:headlamp || true)
        [ "${can_list}" = no ] || fail "Headlamp's service account has rights in the cluster"
        pod_security=$(wl label --dry-run=server --overwrite namespace headlamp pod-security.kubernetes.io/enforce=restricted 2>&1)
        case ${pod_security} in
            *violate*) fail "Headlamp's pod does not meet Pod Security's restricted level" ;;
            *) ;;
        esac
        headlamp_pods() { wl get --raw '/api/v1/namespaces/headlamp/services/http:headlamp:80/proxy/clusters/main/api/v1/pods?limit=1' 2>&1; }
        headlamp_lists_pods() { headlamp_pods | jq -e '.kind == "PodList"' > /dev/null 2>&1; }
        headlamp_refuses() {
            # shellcheck disable=SC2310 # the request failing is the answer looked for.
            if answer=$(headlamp_pods); then
                seen="listed: $(printf '%s' "${answer}" | tr '\n' ' ' | cut -c1-400)"
                return 1
            fi
            seen="refused: $(printf '%s' "${answer}" | tr '\n' ' ' | cut -c1-400)"
            case ${answer} in
                *Unauthorized* | *Forbidden* | *forbidden*) ;;
                *) return 1 ;;
            esac
        }
        headlamp_flag() {
            # shellcheck disable=SC2310 # a Deployment not read yet is no answer, polled again.
            args=$(wl -n headlamp get deployment/headlamp -o jsonpath='{.spec.template.spec.containers[0].args}') || return 1
            case ${args} in
                *-unsafe-use-service-account-token*) [ "$1" = present ] ;;
                *) [ "$1" = absent ] ;;
            esac
        }
        headlamp_can() {
            # shellcheck disable=SC2310 # can-i exits non-zero for its answer no, which the caller reads.
            wl auth can-i "$1" "$2" --all-namespaces --as=system:serviceaccount:headlamp:headlamp 2> /dev/null || true
        }
        until_true 120 "Headlamp refuses to list pods without a token" headlamp_refuses
        measured "" control_plane_use "${work}/workload" headlamp

        step "Headlamp read-only for everyone"
        set_variable headlamp '{"enabled":true,"access":"view"}'
        until_true 600 "Headlamp started with its own account" headlamp_flag present
        wl -n headlamp rollout status deployment/headlamp --timeout=10m
        until_true 120 "Headlamp lists pods without a token" headlamp_lists_pods
        can_list=$(headlamp_can list pods)
        [ "${can_list}" = yes ] || fail "Headlamp's service account cannot list pods"
        for denied in "get secrets" "list secrets" "create pods" "delete deployments" "list nodes"; do
            # shellcheck disable=SC2086 # the verb and the resource, split on purpose.
            allowed=$(headlamp_can ${denied})
            [ "${allowed}" = no ] || fail "Headlamp's service account may ${denied}"
        done

        step "Headlamp back to everyone's own token"
        set_variable headlamp '{"enabled":true}'
        until_true 600 "Headlamp started without its own account" headlamp_flag absent
        wl -n headlamp rollout status deployment/headlamp --timeout=10m
        can_list=$(headlamp_can list pods)
        [ "${can_list}" = no ] || fail "Headlamp's service account keeps its view binding"
        until_true 120 "Headlamp refuses to list pods without a token again" headlamp_refuses
    fi

    if on kyverno; then
        step "pod security enforced, with Kyverno switched on"
        privileged_pod() {
            wl -n "$1" run e2e-privileged --image="${pause_image}" --restart=Never --dry-run=server \
                --overrides="{\"apiVersion\":\"v1\",\"spec\":{\"containers\":[{\"name\":\"e2e-privileged\",\"image\":\"${pause_image}\",\"securityContext\":{\"privileged\":true}}]}}" 2>&1
        }
        # shellcheck disable=SC2310 # the refusal is the answer looked for.
        refused=$(privileged_pod default) && fail "a privileged pod is admitted under Pod Security's restricted level"
        case ${refused} in
            *'violates PodSecurity "restricted'*) ;;
            *) fail "a privileged pod is refused for another reason: ${refused}" ;;
        esac
        new_namespace wl e2e-privileged
        wl label namespace e2e-privileged pod-security.kubernetes.io/enforce=privileged
        set_variable podSecurity '{"admission":"restricted","kyverno":"restricted"}'
        kyverno_ready() {
            seen=
            # shellcheck disable=SC2310 # a failed read is a no, polled.
            names=$(wl -n kyverno get deployment -o name) && [ -n "${names}" ] || return 1
            for deployment in ${names}; do
                # shellcheck disable=SC2310 # an unready Deployment is the answer looked for.
                wl -n kyverno rollout status "${deployment}" --timeout=5s > /dev/null 2>&1 || {
                    seen=${deployment}
                    return 1
                }
            done
        }
        until_true 900 "every Kyverno Deployment ready" kyverno_ready
        kyverno_refuses() {
            # shellcheck disable=SC2310 # admitted is a retry until the policies are in place.
            out=$(privileged_pod e2e-privileged) && {
                seen="admitted, the policy: $(wl get validatingpolicies.policies.kyverno.io disallow-privileged-containers --no-headers -o wide 2>&1)"
                return 1
            }
            case ${out} in
                *'.kyverno.svc'*'" denied the request: Policy '*) ;;
                *)
                    seen=${out}
                    return 1
                    ;;
            esac
        }
        until_true 900 "Kyverno refuses a privileged pod" kyverno_refuses
        pod_security=$(wl label --dry-run=server --overwrite namespace kyverno pod-security.kubernetes.io/enforce=restricted 2>&1)
        case ${pod_security} in
            *violate*) fail "Kyverno's pods do not meet Pod Security's restricted level: ${pod_security}" ;;
            *) ;;
        esac
        measured "" control_plane_use "${work}/workload" kyverno
    fi

    if on istio; then
        step "Istio switched on, the mesh's traffic over mutual TLS"
        set_variable istio '{"enabled":true}'
        until_true 900 "istiod available" wl -n istio-system wait --for=condition=Available deployment/istiod --timeout=10s
        until_true 600 "ztunnel on every node" wl -n istio-node rollout status daemonset/ztunnel --timeout=10s
        until_true 600 "istio-cni on every node" wl -n istio-node rollout status daemonset/istio-cni-node --timeout=10s
        new_namespace wl e2e-mesh
        wl label namespace e2e-mesh istio.io/dataplane-mode=ambient
        new_namespace wl e2e-plain
        agnhost_deployment e2e-mesh server netexec --http-port=8080
        agnhost_deployment e2e-mesh client pause
        agnhost_deployment e2e-plain client pause
        wl -n e2e-mesh wait --for=condition=Available deployment/server deployment/client --timeout=5m
        wl -n e2e-plain wait --for=condition=Available deployment/client --timeout=5m
        redirected() {
            # shellcheck disable=SC2310 # polled with set -e off, so a failed request is only a retry.
            marks=$(wl -n e2e-mesh get pods -l 'app in (server,client)' -o jsonpath='{.items[*].metadata.annotations.ambient\.istio\.io/redirection}') &&
                [ "${marks}" = "enabled enabled" ]
        }
        until_true 120 "the mesh's pods redirected through ztunnel" redirected
        fetch() {
            mesh_ip=$(KUBECONFIG=${work}/workload kubectl -n e2e-mesh get pods -l app=server --field-selector=status.phase=Running \
                -o jsonpath='{.items[0].status.podIP}' 2>&1) &&
                KUBECONFIG=${work}/workload kubectl -n "$1" exec deployment/client -- curl -sS --max-time 5 "http://${mesh_ip}:8080/hostname" 2>&1
        }
        # shellcheck disable=SC2310 # polled with set -e off, so a failed fetch is only a retry.
        fetches() { fetched=$(fetch "$1") && [ "${fetched}" = server ]; }
        until_true 60 "a client outside the mesh reaches the server while mutual TLS is optional" fetches e2e-plain
        wl -n e2e-mesh apply -f - << 'EOF'
apiVersion: security.istio.io/v1
kind: PeerAuthentication
metadata:
  name: strict
spec:
  mtls:
    mode: STRICT
EOF
        plain_refused() { fetch e2e-plain | grep -qE '^curl: \((52|56)\)'; }
        until_true 120 "a client outside the mesh refused once mutual TLS is required" plain_refused
        until_true 60 "a client in the mesh reaches the server" fetches e2e-mesh
        mesh_identity() { wl -n istio-node logs -l app=ztunnel --tail=-1 --prefix=false | grep -q 'spiffe://cluster.local/ns/e2e-mesh/sa/default'; }
        until_true 60 "ztunnel names the client's workload identity" mesh_identity

        wl -n e2e-mesh expose deployment/server --port=8080
        wl -n e2e-mesh apply -f - << 'EOF'
apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata:
  name: waypoint
spec:
  gatewayClassName: istio-waypoint
  listeners:
    - name: mesh
      port: 15008
      protocol: HBONE
---
apiVersion: security.istio.io/v1
kind: AuthorizationPolicy
metadata:
  name: no-echo
spec:
  targetRefs:
    - group: gateway.networking.k8s.io
      kind: Gateway
      name: waypoint
  action: DENY
  rules:
    - to:
        - operation:
            paths: ["/echo"]
EOF
        until_true 300 "the waypoint programmed" wl -n e2e-mesh wait --for=condition=Programmed gateway/waypoint --timeout=10s
        wl -n e2e-mesh label service server istio.io/use-waypoint=waypoint
        status() { wl -n e2e-mesh exec deployment/client -- curl -sS --max-time 5 -o /dev/null -w '%{http_code}' "http://server:8080$1" 2>&1; }
        # shellcheck disable=SC2310 # polled with set -e off, so a failed request is only a retry.
        waypoint_denies() { denied=$(status '/echo?msg=x') && passed=$(status /hostname) && [ "${denied}" = 403 ] && [ "${passed}" = 200 ]; }
        until_true 120 "the waypoint refuses /echo and passes /hostname" waypoint_denies
        wl -n e2e-mesh label service server istio.io/use-waypoint-
        wl -n e2e-mesh delete authorizationpolicy/no-echo gateway/waypoint
        until_true 120 "the waypoint's pods gone" absent wl -n e2e-mesh get deployment/waypoint
        measured "" control_plane_use "${work}/workload" istio
    fi

    if on monitoring; then
        step "monitoring switched on"
        set_variable monitoring '{"enabled":true}'
        prometheus=statefulset/prometheus-kube-prometheus-stack-prometheus
        until_true 1200 "Prometheus installed" sh -c "KUBECONFIG=${work}/workload kubectl -n monitoring get ${prometheus} >/dev/null 2>&1"
        wl -n monitoring rollout status "${prometheus}" --timeout=15m
        jobs="apiserver kubelet coredns kube-state-metrics node-exporter kube-etcd"
        case ${distribution} in
            k3s) ;;
            talos)
                jobs="${jobs} kube-proxy"
                control_plane_pods=$(wl -n kube-system get pods -l 'component in (kube-controller-manager,kube-scheduler)' -o json)
                if printf '%s' "${control_plane_pods}" |
                    jq -e '(.items | length > 0) and all(.items[]; any(.spec.containers[].command[]?; startswith("--tls-cert-file=")))' > /dev/null; then
                    jobs="${jobs} kube-controller-manager kube-scheduler"
                fi
                ;;
            *) jobs="${jobs} kube-controller-manager kube-scheduler kube-proxy" ;;
        esac
        targets='/api/v1/namespaces/monitoring/services/http:kube-prometheus-stack-prometheus:9090/proxy/api/v1/targets?state=active'
        all_up() {
            # shellcheck disable=SC2310 # wl wraps one kubectl call; a failed request is only a retry.
            active=$(wl get --raw "${targets}") || return 1
            for job in ${jobs}; do
                printf '%s' "${active}" | jq -e --arg j "${job}" 'any(.data.activeTargets[]; .labels.job == $j)' > /dev/null || return 1
            done
            printf '%s' "${active}" | jq -e 'all(.data.activeTargets[]; .health == "up")' > /dev/null
        }
        deadline=$(($(date +%s) + 900))
        # shellcheck disable=SC2310 # polled with set -e off, so a failed request is only a retry.
        until all_up; do
            now=$(date +%s)
            if [ "${now}" -ge "${deadline}" ]; then
                active=$(wl get --raw "${targets}")
                for job in ${jobs}; do
                    printf '%s' "${active}" | jq -e --arg j "${job}" 'any(.data.activeTargets[]; .labels.job == $j)' > /dev/null ||
                        echo "no target for ${job}" >&2
                done
                printf '%s' "${active}" | jq -r '.data.activeTargets[] | select(.health != "up") | "\(.labels.job) \(.scrapeUrl): \(.lastError)"' >&2
                wl -n kube-system get daemonsets -o wide >&2
                wl get pods -A -o wide | awk 'NR == 1 || $3 !~ /^([0-9]+)\/\1$/ || $4 != "Running"' >&2
                wl -n kube-system get events --field-selector type=Warning >&2
                fail "monitoring does not reach every component"
            fi
            sleep 10
        done
        if [ "${distribution}" = k3s ]; then
            has_series() {
                query=$(printf '%s' "$1" | jq -sRr @uri)
                # shellcheck disable=SC2310 # wl wraps one kubectl call; a failed request is only a retry.
                found=$(wl get --raw "/api/v1/namespaces/monitoring/services/http:kube-prometheus-stack-prometheus:9090/proxy/api/v1/query?query=${query}") || return 1
                printf '%s' "${found}" | jq -e '.data.result | length > 0' > /dev/null
            }
            for series in 'workqueue_adds_total{job="kubelet",name="deployment"}' \
                'scheduler_schedule_attempts_total{job="kubelet"}' \
                'kubeproxy_sync_proxy_rules_duration_seconds_count{job="kubelet"}'; do
                until_true 300 "${series} in Prometheus" has_series "${series}"
            done
        fi
        pod_security=$(wl label --dry-run=server --overwrite namespace monitoring pod-security.kubernetes.io/enforce=restricted 2>&1)
        case ${pod_security} in
            *violate*) fail "monitoring's pods do not meet Pod Security's restricted level: ${pod_security}" ;;
            *) ;;
        esac
        measured "" control_plane_use "${work}/workload" monitoring

        until_true 300 "the alerts identity's token beside the cluster" identity_kubeconfig alerts
        alerts_read() {
            KUBECONFIG="${work}/alerts" kubectl get --raw \
                '/api/v1/namespaces/monitoring/services/kube-prometheus-stack-alertmanager:http-web/proxy/api/v2/alerts?active=true' |
                jq -e 'type == "array"' > /dev/null
        }
        until_true 300 "the alerts identity reads Alertmanager's alerts" alerts_read
        refused alerts create services/kube-prometheus-stack-alertmanager:http-web --subresource=proxy -n monitoring
        refused alerts get services/kube-prometheus-stack-prometheus:http-web --subresource=proxy -n monitoring
        refused alerts list pods -n monitoring
    fi

    if on logs; then
        step "logs switched on, collected on every node"
        set_variable logs '{"enabled":true,"collector":"node","retentionDays":7,"sizeGiB":10}'
        until_true 900 "Loki installed" sh -c "KUBECONFIG=${work}/workload kubectl -n logging get statefulset/loki >/dev/null 2>&1"
        wl -n logging rollout status statefulset/loki --timeout=10m
        until_true 600 "Alloy installed on the nodes" sh -c "KUBECONFIG=${work}/workload kubectl -n logging-node get daemonset/alloy-node >/dev/null 2>&1"
        wl -n logging-node rollout status daemonset/alloy-node --timeout=10m
        until_true 600 "Alloy's events collector installed" sh -c "KUBECONFIG=${work}/workload kubectl -n logging get deployment/alloy >/dev/null 2>&1"
        wl -n logging rollout status deployment/alloy --timeout=10m
        grafana_deployment=deployment/kube-prometheus-stack-grafana
        grafana_mounts() {
            wl -n monitoring get "${grafana_deployment}" -o json |
                jq -e 'any(.spec.template.spec.volumes[]; .secret.secretName == "kubehenge-loki-client")' > /dev/null
        }
        until_true 600 "Grafana mounts its Loki client certificate" grafana_mounts
        wl -n monitoring rollout status "${grafana_deployment}" --timeout=10m
        grafana_user=$(wl -n monitoring get secret kube-prometheus-stack-grafana -o jsonpath='{.data.admin-user}' | base64 -d)
        grafana_password=$(wl -n monitoring get secret kube-prometheus-stack-grafana -o jsonpath='{.data.admin-password}' | base64 -d)
        KUBECONFIG="${work}/workload" kubectl -n monitoring port-forward "${grafana_deployment}" 0:3000 > "${work}/grafana-forward.log" 2>&1 &
        grafana_pid=$!
        await_forward "${work}/grafana-forward.log" "${grafana_pid}"
        grafana_port=${forward_port}
        grafana() {
            grafana_path=$1
            shift
            curl -sS --fail --max-time 30 -u "${grafana_user}:${grafana_password}" "$@" "http://127.0.0.1:${grafana_port}${grafana_path}"
        }
        until_true 60 "Grafana reached" grafana /api/health
        # shellcheck disable=SC2310 # polled with set -e off, so a failed request is only a retry.
        loki_healthy() { health=$(grafana /api/datasources/uid/loki/health) && printf '%s' "${health}" | jq -e '.status == "OK"' > /dev/null; }
        until_true 300 "Grafana reaches Loki with its client certificate" loki_healthy
        lines() {
            query=$(jq -cn --arg e "$1" '{from: "now-1h", to: "now", queries: [{refId: "A", datasource: {uid: "loki", type: "loki"}, expr: $e, queryType: "range", maxLines: 1000}]}')
            # shellcheck disable=SC2310 # its failure is returned.
            found=$(grafana /api/ds/query -X POST -H 'Content-Type: application/json' -d "${query}") || return 1
            printf '%s' "${found}" | jq --arg t "$2" '[.results.A.frames[]?.data.values[]? | arrays | .[] | strings | select(contains($t))] | length'
        }
        # shellcheck disable=SC2310 # polled with set -e off, so a failed query is only a retry.
        logged() { count=$(lines "$1" "$2") && [ "${count}" -ge 1 ]; }
        # shellcheck disable=SC2310 # the refusal is the answer looked for.
        wl get --request-timeout=20s --raw /api/v1/namespaces/logging/services/https:loki:3100/proxy/loki/api/v1/labels > /dev/null 2>&1 &&
            fail "Loki answers a client it does not know"
        new_namespace wl e2e-logs
        log_pod() {
            wl -n e2e-logs apply -f - << EOF
apiVersion: v1
kind: Pod
metadata:
  name: $1
spec:
  restartPolicy: Never
  securityContext:
    runAsNonRoot: true
    runAsUser: 65532
    seccompProfile:
      type: RuntimeDefault
  containers:
    - name: log
      image: ${agnhost}
      command: [sh, -c, "echo $2; $4"]
      ports: $3
      resources:
        requests: {cpu: 10m, memory: 16Mi}
        limits: {memory: 128Mi}
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          drop: [ALL]
EOF
        }
        short_line=e2e-short-lived-${suffix}
        log_pod short "${short_line}" '[]' 'true'
        wl -n e2e-logs wait --for=jsonpath='{.status.phase}'=Succeeded pod/short --timeout=5m
        until_true 300 "the short-lived pod's line in Loki" logged '{namespace="e2e-logs", pod="short", container="log", job="pods"}' "${short_line}"
        if [ "${distribution}" = talos ]; then
            collector=$(wl -n logging-node get daemonset/alloy-node -o json)
            audit_dir=$(printf '%s' "${collector}" | jq -r '.spec.template.spec.volumes[] | select(.name == "audit") | .hostPath.path')
            [ "${audit_dir}" = /var/log/audit/kube ] || fail "the collector reads the audit log from '${audit_dir}', not /var/log/audit/kube"
            printf '%s' "${collector}" | jq -e 'any(.spec.template.spec.volumes[]; .name == "journal") | not' > /dev/null ||
                fail "the collector mounts a journal Talos does not keep"
            until_true 300 "Talos's service logs in Loki" logged '{job="talos", unit="kubelet"}' ""
            until_true 300 "the nodes' kernel logs in Loki" logged '{job="talos", unit="kernel"}' ""
        else
            until_true 300 "the nodes' journals in Loki" logged '{job="journal"}' ""
        fi
        until_true 300 "the API server's audit log in Loki" logged '{job="audit"} |= "e2e-logs"' '"name":"short"'
        wl -n e2e-logs delete pod/short --wait --timeout=2m
        pod_security=$(wl label --dry-run=server --overwrite namespace logging pod-security.kubernetes.io/enforce=restricted 2>&1)
        case ${pod_security} in
            *violate*) fail "Loki's and the events collector's pods do not meet Pod Security's restricted level: ${pod_security}" ;;
            *) ;;
        esac
        measured "" control_plane_use "${work}/workload" logs

        step "log outputs keep their lines while the receiver is away, across a restart of Alloy"
        new_namespace wl e2e-sink
        alloy_image=$(wl -n logging-node get daemonset/alloy-node -o jsonpath='{.spec.template.spec.containers[?(@.name=="alloy")].image}')
        wl -n e2e-sink apply -f - << EOF
apiVersion: v1
kind: ConfigMap
metadata:
  name: sink
data:
  config.alloy: |
    otelcol.receiver.otlp "otlp" {
      http {
        endpoint = "0.0.0.0:4318"
      }
      output {
        logs = [otelcol.exporter.loki.otlp.input]
      }
    }
    otelcol.exporter.loki "otlp" {
      forward_to = [loki.process.otlp.receiver]
    }
    loki.process "otlp" {
      stage.static_labels {
        values = {sink = "otlp"}
      }
      forward_to = [loki.process.marked.receiver]
    }
    loki.source.syslog "syslog" {
      listener {
        address = "0.0.0.0:5514"
        labels  = {sink = "syslog"}
      }
      forward_to = [loki.process.marked.receiver]
    }
    loki.source.api "loki" {
      http {
        listen_address = "0.0.0.0"
        listen_port    = 3100
      }
      labels     = {sink = "loki"}
      forward_to = [loki.process.marked.receiver]
    }
    loki.process "marked" {
      stage.match {
        selector = "{sink=~\".+\"} !~ \"e2e-mark-\""
        action   = "drop"
      }
      forward_to = [loki.echo.marked.receiver]
    }
    loki.echo "marked" {}
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: sink
spec:
  selector:
    matchLabels: {app: sink}
  template:
    metadata:
      labels: {app: sink}
    spec:
      securityContext:
        runAsNonRoot: true
        runAsUser: 65532
        seccompProfile:
          type: RuntimeDefault
      containers:
        - name: alloy
          image: ${alloy_image}
          args: [run, --stability.level=experimental, --storage.path=/tmp/alloy, /etc/sink/config.alloy]
          ports:
            - containerPort: 4318
            - containerPort: 5514
            - containerPort: 3100
          readinessProbe:
            tcpSocket: {port: 3100}
          resources:
            requests: {cpu: 10m, memory: 64Mi}
            limits: {memory: 256Mi}
          securityContext:
            allowPrivilegeEscalation: false
            capabilities:
              drop: [ALL]
          volumeMounts:
            - {name: config, mountPath: /etc/sink}
            - {name: tmp, mountPath: /tmp}
      volumes:
        - name: config
          configMap: {name: sink}
        - name: tmp
          emptyDir: {}
---
apiVersion: v1
kind: Service
metadata:
  name: sink
spec:
  selector: {app: sink}
  ports:
    - {name: otlp, port: 4318}
    - {name: syslog, port: 5514}
    - {name: loki, port: 3100}
EOF
        wl -n e2e-sink rollout status deployment/sink --timeout=5m
        sink=sink.e2e-sink.svc
        outputs=$(jq -cn --arg h "${sink}" '[
            {name: "sink-otlp", kind: "otlp", endpoint: "http://\($h):4318", streams: ["audit"]},
            {name: "sink-syslog", kind: "syslog", endpoint: "tcp://\($h):5514", streams: ["audit"]},
            {name: "sink-loki", kind: "loki", endpoint: "http://\($h):3100/loki/api/v1/push", streams: ["audit"]}]')
        set_variable logs "{\"enabled\":true,\"collector\":\"node\",\"retentionDays\":7,\"sizeGiB\":10,\"outputs\":${outputs}}"
        sink_configured() { wl -n logging-node get configmap alloy-node -o yaml | grep -q out_sink_loki; }
        until_true 600 "Alloy given the outputs" sink_configured
        wl -n logging-node rollout status daemonset/alloy-node --timeout=10m
        mark() { wl -n e2e-sink create configmap "e2e-mark-$1"; }
        arrived() {
            received=$(wl -n e2e-sink logs deployment/sink) || return 1
            for kind in otlp syslog loki; do
                for marker in "$@"; do
                    printf '%s\n' "${received}" | grep -F "e2e-mark-${marker}" | grep -qF "sink=\\\"${kind}\\\"" || return 1
                done
            done
        }
        mark before
        until_true 300 "every output's receiver has a line" arrived before
        wl -n e2e-sink scale deployment/sink --replicas=0
        wl -n e2e-sink wait --for=delete pod -l app=sink --timeout=2m
        mark away
        until_true 120 "the cluster's Loki goes on while the outputs are away" logged '{job="audit"}' e2e-mark-away
        sleep 300
        wl -n logging-node rollout restart daemonset/alloy-node
        wl -n logging-node rollout status daemonset/alloy-node --timeout=10m
        mark restarted
        until_true 120 "the cluster's Loki goes on after the restart" logged '{job="audit"}' e2e-mark-restarted
        sleep 300
        wl -n e2e-sink scale deployment/sink --replicas=1
        wl -n e2e-sink rollout status deployment/sink --timeout=5m
        until_true 600 "the lines written while the receiver was away arrive at every output" arrived away restarted
        wl delete namespace e2e-sink --wait=false

        step "logs collected through the Kubernetes API instead"
        set_variable logs '{"enabled":true,"collector":"api","retentionDays":7,"sizeGiB":10}'
        until_true 600 "Alloy removed from the nodes" absent wl -n logging-node get daemonset/alloy-node
        wl -n logging rollout status deployment/alloy --timeout=10m
        api_line=e2e-through-the-api-${suffix}
        log_pod ported "${api_line}" '[{"containerPort": 8080}, {"containerPort": 8081}]' 'exec /agnhost pause'
        wl -n e2e-logs wait --for=condition=Ready pod/ported --timeout=5m
        until_true 300 "the pod's line in Loki through the API" logged '{namespace="e2e-logs", pod="ported", job="pods"}' "${api_line}"
        # shellcheck disable=SC2310 # a failed query fails the step.
        count=$(lines '{namespace="e2e-logs", pod="ported", job="pods"}' "${api_line}") || fail "cannot query Loki"
        [ "${count}" = 1 ] || fail "the pod's line arrived ${count} times"
        wl delete namespace e2e-logs --wait --timeout=5m

        step "logs collected on every node again"
        set_variable logs '{"enabled":true,"collector":"node","retentionDays":7,"sizeGiB":10}'
        until_true 600 "Alloy installed on the nodes" sh -c "KUBECONFIG=${work}/workload kubectl -n logging-node get daemonset/alloy-node >/dev/null 2>&1"
        wl -n logging-node rollout status daemonset/alloy-node --timeout=10m
    fi

    if on backups; then
        step "backups with Velero: a volume and a Secret backed up, deleted and restored"
        marker=$(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')
        set_variable backups "{\"enabled\":true,\"target\":\"${KUBEHENGE_E2E_BACKUP_TARGET}\"}"
        velero_ready "${work}/workload"
        pod_security=$(wl label --dry-run=server --overwrite namespace velero pod-security.kubernetes.io/enforce=restricted 2>&1)
        server_violations=$(printf '%s\n' "${pod_security}" | grep '^Warning: velero-' || true)
        [ -z "${server_violations}" ] || fail "Velero's server does not meet Pod Security's restricted level: ${server_violations}"
        can() {
            # shellcheck disable=SC2310 # can-i exits non-zero for its answer no, which the caller reads.
            as_identity "${work}/workload" "$1" -n velero auth can-i "$2" "$3" 2> /dev/null || true
        }
        until_true 300 "the interface's identities in the cluster" sh -c \
            "kubectl -n ${ns} get secret ${name}-backups ${name}-restores > /dev/null 2>&1"
        for check in "${name}-backups create backups.velero.io yes" "${name}-backups create restores.velero.io no" \
            "${name}-backups create deletebackuprequests.velero.io yes" "${name}-backups delete backups.velero.io no" \
            "${name}-backups create downloadrequests.velero.io yes" "${name}-backups get downloadrequests.velero.io yes" \
            "${name}-backups get secrets no" "${name}-restores create restores.velero.io yes" \
            "${name}-restores get backupstoragelocations.velero.io yes" "${name}-restores create deletebackuprequests.velero.io no" \
            "${name}-restores get secrets no"; do
            # shellcheck disable=SC2086 # the check's words are the arguments.
            set -- ${check}
            answer=$(can "$1" "$2" "$3")
            [ "${answer}" = "$4" ] || fail "$1 may $2 $3: ${answer}, not $4"
        done
        new_namespace wl e2e-backup
        wl -n e2e-backup create secret generic e2e --from-literal=marker="${marker}"
        wl -n e2e-backup create configmap e2e --from-literal=marker="${marker}"
        new_namespace wl e2e-backup-also
        wl -n e2e-backup-also create configmap e2e --from-literal=marker="${marker}"
        volume_claim "${work}/workload" e2e-backup
        volume_pod "${work}/workload" e2e-backup data
        wl -n e2e-backup wait --for=condition=Ready pod/data --timeout=10m
        wl -n e2e-backup exec data -- sh -c "printf '%s' '${marker}' > /data/marker"
        template=$(wl -n velero get schedule velero-scheduled -o json | jq -c .spec.template)
        excluded=$(printf '%s' "${template}" | jq -r '.excludedNamespaces | index("kube-system")')
        [ "${excluded}" != null ] || fail "the schedule backs kube-system up"
        back_up_now "${work}/workload" "${name}" e2e
        until_true 1200 "the backup completed" velero_phase "${work}/workload" backup e2e Completed
        volume_backups=$(wl -n velero get podvolumebackups -l velero.io/backup-name=e2e -o json |
            jq '[.items[] | select(.spec.pod.namespace == "e2e-backup" and .status.phase == "Completed")] | length')
        [ "${volume_backups}" = 1 ] || fail "the pod's volume was not backed up: ${volume_backups} volume backups"
        measured "" control_plane_use "${work}/workload" backups

        step "the backup in the S3 store: under the cluster's own prefix, encrypted"
        keys=$(s3 "${s3_endpoint}/${bucket}?list-type=2&max-keys=1000" | grep -o '<Key>[^<]*</Key>' | sed 's/<[^>]*>//g')
        stray=$(printf '%s\n' "${keys}" | grep -v -e "^${prefix}/" -e "^${etcd_prefix}/" -e "^${upload_prefix:-${etcd_prefix}}/" -e '^$' || true)
        [ -z "${stray}" ] || fail "objects outside the cluster's prefix ${prefix}: ${stray}"
        printf '%s\n' "${keys}" | grep -q "^${prefix}/kopia/e2e-backup/" || fail "no Kopia repository for e2e-backup under ${prefix}"
        tarball="${s3_endpoint}/${bucket}/${prefix}/backups/e2e/e2e.tar.gz"
        plain=$(curl -sS --cacert "${KUBEHENGE_E2E_BACKUP_CA}" --aws-sigv4 "aws:amz:${region}:s3" --user "${s3_key}:${s3_secret}" \
            -o /dev/null -w '%{http_code}' "${tarball}")
        [ "${plain}" = 400 ] || fail "the backup was read without its SSE-C key: HTTP ${plain}"
        sse_key=$(kubectl -n "${ns}" get secret "${name}-backup-keys" -o jsonpath='{.data.sse-c-key}')
        sse_md5=$(printf '%s' "${sse_key}" | base64 -d | openssl dgst -md5 -binary | base64)
        s3 -H 'x-amz-server-side-encryption-customer-algorithm: AES256' -H "x-amz-server-side-encryption-customer-key: ${sse_key}" \
            -H "x-amz-server-side-encryption-customer-key-MD5: ${sse_md5}" -o "${work}/e2e.tar.gz" "${tarball}"
        contents=$(tar -tzf "${work}/e2e.tar.gz")
        printf '%s\n' "${contents}" | grep -q '/namespaces/kube-system/' && fail "the backup holds kube-system"
        secret_json=$(tar -xzOf "${work}/e2e.tar.gz" resources/secrets/namespaces/e2e-backup/e2e.json)
        backed_up=$(printf '%s' "${secret_json}" | jq -r .data.marker | base64 -d)
        [ "${backed_up}" = "${marker}" ] || fail "the backup does not hold the Secret"
        printf '%s\n' "${contents}" | grep -qx 'resources/configmaps/namespaces/e2e-backup-also/e2e.json' ||
            fail "the backup does not hold e2e-backup-also"
        grep -r -q -F "${marker}" "${work}/s3-data" && fail "the store keeps the volume's data unencrypted"

        step "the namespaces deleted, and one of them restored with its volume's data"
        wl delete namespace e2e-backup e2e-backup-also --wait --timeout=5m
        restore_e2e() {
            restore_spec=$(printf '%s' "$2" | jq -c '{backupName: "e2e"} + .')
            restore_backup "${work}/workload" "${name}" "$1" "${restore_spec}"
        }
        restore_e2e e2e '{"includedNamespaces":["e2e-backup"],"restorePVs":true}'
        wl -n e2e-backup wait --for=condition=Ready pod/data --timeout=10m
        restored=$(wl -n e2e-backup exec data -- cat /data/marker)
        [ "${restored}" = "${marker}" ] || fail "the volume's data did not come back: ${restored}"
        restored=$(wl -n e2e-backup get secret e2e -o jsonpath='{.data.marker}' | base64 -d)
        [ "${restored}" = "${marker}" ] || fail "the Secret did not come back"
        # shellcheck disable=SC2310 # absent's answer is what is checked.
        absent wl get namespace e2e-backup-also || fail "a restore of e2e-backup alone brought e2e-backup-also back"

        step "a restore of one kind, leaving what the cluster has, its results read as the interface reads them"
        wl -n e2e-backup patch secret e2e --type=merge -p '{"stringData":{"marker":"changed"}}'
        restore_e2e e2e-secrets '{"includedNamespaces":["e2e-backup"],"includedResources":["secrets"],"restorePVs":true}'
        kept=$(wl -n e2e-backup get secret e2e -o jsonpath='{.data.marker}' | base64 -d)
        [ "${kept}" = changed ] || fail "the restore replaced the Secret the cluster had: ${kept}"
        download=$(jq -n '{apiVersion: "velero.io/v1", kind: "DownloadRequest", metadata: {generateName: "e2e-secrets-", namespace: "velero"},
        spec: {target: {kind: "RestoreResults", name: "e2e-secrets"}}}' |
            as_identity "${work}/workload" "${name}-backups" create -f - -o jsonpath='{.metadata.name}')
        results_signed() {
            # shellcheck disable=SC2310 # polled with set -e off, so a failed request is only a retry.
            results_link=$(as_identity "${work}/workload" "${name}-backups" -n velero get downloadrequest "${download}" -o json |
                jq -r 'select(.status.phase == "Processed") | .status.downloadURL // empty') && [ -n "${results_link}" ]
        }
        until_true 120 "Velero's link to the restore's results" results_signed
        host_of() { python3 -c 'import sys, urllib.parse; u = urllib.parse.urlsplit(sys.argv[1]); print(u.scheme + "://" + u.netloc)' "$1"; }
        link_host=$(host_of "${results_link}")
        target_host=$(host_of "${s3_endpoint}")
        [ "${link_host}" = "${target_host}" ] || fail "Velero's link leads to ${link_host}, not to the target at ${target_host}"
        SSE_KEY=${sse_key} python3 -c 'import os, sys, urllib.parse
link = sys.argv[1]
params = {k.lower() for k in urllib.parse.parse_qs(urllib.parse.urlsplit(link).query)}
sys.exit(1 if "x-amz-server-side-encryption-customer-key" in params or os.environ["SSE_KEY"] in urllib.parse.unquote(link) else 0)' \
            "${results_link}" || fail "Velero's link carries the SSE-C key"
        plain=$(curl -sS --cacert "${KUBEHENGE_E2E_BACKUP_CA}" -o /dev/null -w '%{http_code}' "${results_link}")
        case ${plain} in
            2??) fail "the restore's results were read without the SSE-C key: HTTP ${plain}" ;;
            *) ;;
        esac
        curl -sS --fail --cacert "${KUBEHENGE_E2E_BACKUP_CA}" -H 'x-amz-server-side-encryption-customer-algorithm: AES256' \
            -H "x-amz-server-side-encryption-customer-key: ${sse_key}" -H "x-amz-server-side-encryption-customer-key-MD5: ${sse_md5}" \
            -o "${work}/results.gz" "${results_link}"
        results=$(gzip -dc "${work}/results.gz")
        result_errors=$(printf '%s' "${results}" | jq -c '[.errors // {} | (.velero // [])[], (.cluster // [])[], ((.namespaces // {}) | .[][])]')
        [ "${result_errors}" = '[]' ] || fail "the restore's results hold errors: ${result_errors}"
        namespace_warnings=$(printf '%s' "${results}" | jq -c '.warnings.namespaces["e2e-backup"] // []')
        printf '%s' "${namespace_warnings}" | jq -e 'any(contains("Secret:e2e already exists"))' > /dev/null ||
            fail "the restore's results do not tell, for e2e-backup, that its Secret was kept: ${namespace_warnings}"

        step "a backup deleted as the interface deletes one, gone from Velero and from the store"
        back_up_now "${work}/workload" "${name}" e2e-deleted
        until_true 1200 "the backup to delete completed" velero_phase "${work}/workload" backup e2e-deleted Completed
        store_keys() {
            listing=$(s3 "${s3_endpoint}/${bucket}?list-type=2&max-keys=1000&prefix=${prefix}/$1/")
            printf '%s' "${listing}" | grep -o '<Key>[^<]*</Key>' | sed 's/<[^>]*>//g'
        }
        in_store=$(store_keys backups/e2e-deleted)
        [ -n "${in_store}" ] || fail "backup e2e-deleted is not in the store"
        uid=$(wl -n velero get backup e2e-deleted -o jsonpath='{.metadata.uid}')
        jq -n --arg uid "${uid}" '{apiVersion: "velero.io/v1", kind: "DeleteBackupRequest",
        metadata: {generateName: "e2e-deleted-", namespace: "velero", labels: {"velero.io/backup-name": "e2e-deleted", "velero.io/backup-uid": $uid}},
        spec: {backupName: "e2e-deleted"}}' | as_identity "${work}/workload" "${name}-backups" create -f -
        backup_deleted() {
            # shellcheck disable=SC2310 # the absence is the answer looked for.
            absent wl -n velero get backup e2e-deleted && return
            # shellcheck disable=SC2310 # polled with set -e off, so a failed request is only a retry.
            deletion_errors=$(wl -n velero get deletebackuprequests -l velero.io/backup-name=e2e-deleted -o json |
                jq -c '[.items[] | select(.status.phase == "Processed") | .status.errors // [] | .[]]') || return 1
            [ "${deletion_errors}" = '[]' ] || fail "Velero did not delete backup e2e-deleted: ${deletion_errors}"
            return 1
        }
        until_true 600 "Velero deleted the backup" backup_deleted
        left=$(store_keys backups/e2e-deleted)
        [ -z "${left}" ] || fail "the deleted backup is still in the store: ${left}"
        # shellcheck disable=SC2310 # a failed read fails the test with the reason.
        wl -n velero get backup e2e > /dev/null || fail "deleting one backup took another with it"

        step "a restore without the volumes' data: the objects back, on a new, empty volume"
        wl delete namespace e2e-backup --wait --timeout=5m
        restore_e2e e2e-no-data '{"includedNamespaces":["e2e-backup"],"excludedResources":["configmaps","pods"],"restorePVs":false}'
        restored=$(wl -n e2e-backup get secret e2e -o jsonpath='{.data.marker}' | base64 -d)
        [ "${restored}" = "${marker}" ] || fail "the Secret did not come back"
        wl -n e2e-backup get persistentvolumeclaim data > /dev/null
        # shellcheck disable=SC2310 # absent's answer is what is checked.
        absent wl -n e2e-backup get configmap e2e || fail "a restore leaving ConfigMaps out brought one back"
        # shellcheck disable=SC2310 # absent's answer is what is checked.
        absent wl -n e2e-backup get pod data || fail "a restore without the volumes' data brought the pod back"
        volume_restores=$(wl -n velero get podvolumerestores -l velero.io/restore-name=e2e-no-data -o json | jq '.items | length')
        [ "${volume_restores}" = 0 ] || fail "a restore without the volumes' data restored ${volume_restores} volumes"
        volume_pod "${work}/workload" e2e-backup fresh
        wl -n e2e-backup wait --for=condition=Ready pod/fresh --timeout=10m
        on_volume=$(wl -n e2e-backup exec fresh -- ls -A /data)
        printf '%s\n' "${on_volume}" | grep -qx marker && fail "the volume's data came back with a restore without it"
        wl delete namespace e2e-backup --wait --timeout=5m

        step "the target set to No SSE-C: new backups readable without a key, the older ones still restored"
        class_targets=$(printf '%s' "${class_json}" | jq -r '.metadata.annotations["kubehenge.dev/backup-targets"]')
        offer_targets() {
            jq -n --arg t "$1" '{metadata: {annotations: {"kubehenge.dev/backup-targets": $t}}}' > "${work}/targets.json"
            webhook_retried kubectl -n kubehenge-system patch clusterclass "${class}" --type=merge --patch-file "${work}/targets.json"
            webhook_retried kubectl -n "${ns}" annotate cluster "${name}" --overwrite "e2e/targets=$2"
            until_true 600 "backups going to location $2" sh -c \
                "[ \"\$(KUBECONFIG='${work}/workload' kubectl -n velero get schedule velero-scheduled -o jsonpath='{.spec.template.storageLocation}')\" = $2 ]"
            until_true 300 "Velero reaches location $2" velero_location_available "${work}/workload" "$2"
        }
        plain_targets=$(printf '%s' "${class_targets}" | jq -c --arg t "${KUBEHENGE_E2E_BACKUP_TARGET}" 'map(if .name == $t then .noSSEC = true else . end)')
        offer_targets "${plain_targets}" plain
        back_up_now "${work}/workload" "${name}" e2e-plain
        until_true 1200 "the backup without SSE-C completed" velero_phase "${work}/workload" backup e2e-plain Completed
        plain_folder=$(target_folder "${name}" velero-plain)
        s3 -o /dev/null "${s3_endpoint}/${bucket}/${plain_folder}/backups/e2e-plain/e2e-plain.tar.gz"
        restore_e2e e2e-older '{"includedNamespaces":["e2e-backup-also"]}'
        wl -n e2e-backup-also get configmap e2e > /dev/null
        wl delete namespace e2e-backup-also --wait --timeout=5m
        offer_targets "${class_targets}" default

        step "backups of another cluster read, where they may be"
        backups_on=$(jq -cn --arg t "${KUBEHENGE_E2E_BACKUP_TARGET}" '{enabled: true, target: $t}')
        reading() { printf '%s' "${backups_on}" | jq -c --arg s "$1" '.readFrom = [$s]'; }
        refused_backups() {
            vars=$(kubectl -n "${ns}" get "cluster/${name}" -o json |
                jq -c --argjson v "$2" '[.spec.topology.variables[] | select(.name != "backups")] + [{name: "backups", value: $v}]')
            if out=$(webhook_retried kubectl -n "${ns}" patch "cluster/${name}" --dry-run=server --type=merge \
                -p "{\"spec\":{\"topology\":{\"variables\":${vars}}}}" 2>&1); then
                fail "backups $2 were let in"
            fi
            printf '%s' "${out}" | grep -qF "$1" || fail "backups $2 were refused for another reason: ${out}"
        }
        reads=$(reading "${name}")
        refused_backups "readFrom names the cluster itself" "${reads}"
        reads=$(reading "e2e-none-${suffix}")
        refused_backups "cluster e2e-none-${suffix} has no backup keys beside it" "${reads}"
        if [ -n "${KUBEHENGE_E2E_BACKUP_OTHER_TARGET:-}" ]; then
            reader=$(kubectl -n "${ns}" get "cluster/${name}" -o json |
                jq -c --arg t "${KUBEHENGE_E2E_BACKUP_OTHER_TARGET}" --arg s "${name}" '
                {apiVersion, kind, metadata: {name: "e2e-reader", namespace: .metadata.namespace},
                 spec: (.spec | del(.controlPlaneEndpoint) | .topology.variables = ([.topology.variables[] |
                     select(.name != "backups")] + [{name: "backups", value: {enabled: true, target: $t, readFrom: [$s]}}]))}')
            printf '%s' "${reader}" > "${work}/reader.json"
            if out=$(webhook_retried kubectl create --dry-run=server -f "${work}/reader.json" 2>&1); then
                fail "a cluster backing up to ${KUBEHENGE_E2E_BACKUP_OTHER_TARGET} was let read the backups of ${name}"
            fi
            printf '%s' "${out}" | grep -qF "cluster ${name} does not back up to target ${KUBEHENGE_E2E_BACKUP_OTHER_TARGET}" ||
                fail "a cluster reading the backups of ${name} in another target was refused for another reason: ${out}"
        fi
        gone=e2e-gone-${suffix}
        gone_key=$(head -c 32 /dev/urandom | base64 -w0)
        kubectl -n "${ns}" get secret "${name}-backup-keys" -o json |
            jq --arg n "${gone}-backup-keys" --arg k "${gone_key}" \
                '{apiVersion, kind, type: (.type // "Opaque"), metadata: {name: $n, namespace: .metadata.namespace},
              data: {"repository-password": .data["repository-password"], "sse-c-key": $k}}' |
            kubectl create -f - > /dev/null
        gone_prefix=$(target_folder "${gone}" velero)
        reads=$(reading "${gone}")
        set_variable backups "${reads}"
        source_location() {
            # shellcheck disable=SC2310 # polled with set -e off, so a failed request is only a retry.
            location=$(as_identity "${work}/workload" "${name}-restores" -n velero get backupstoragelocation "cluster-${gone}" -o json 2> /dev/null) || return 1
            printf '%s' "${location}" | jq -e --arg g "${gone}" --arg p "${gone_prefix}" '
            .metadata.annotations["kubehenge.dev/backups-of"] == $g and .metadata.annotations["kubehenge.dev/volume-data"] == "true" and
            .spec.accessMode == "ReadOnly" and .spec.objectStorage.prefix == $p and .status.phase == "Available"' > /dev/null
        }
        until_true 600 "a read-only location of ${gone}'s backups" source_location
        location_key=$(wl -n velero get secret "velero-sse-c-${gone}" -o jsonpath='{.data.key}')
        [ "${location_key}" = "${gone_key}" ] || fail "the location of ${gone}'s backups has not its SSE-C key"
        set_variable backups "${backups_on}"
        until_true 600 "the location of ${gone}'s backups removed" absent wl -n velero get backupstoragelocation "cluster-${gone}"
        until_true 120 "the SSE-C key of ${gone} removed" absent wl -n velero get secret "velero-sse-c-${gone}"
        kubectl -n "${ns}" delete secret "${gone}-backup-keys"
    fi

    if on certManager; then
        step "certificates switched on, from the cluster's own CA"
        set_variable certificates '{"enabled":true,"issuer":"ca","domain":"e2e.test"}'
        ingress_ca=${name}.ingress-ca
        until_true 300 "the cluster's CA beside it" sh -c "kubectl -n ${ns} get secret ${ingress_ca} >/dev/null 2>&1"
        ca_domain=$(kubectl -n "${ns}" get secret "${ingress_ca}" -o jsonpath='{.metadata.annotations.kubehenge\.dev/ingress-ca-domain}')
        [ "${ca_domain}" = e2e.test ] || fail "the cluster's CA records the domain '${ca_domain}', not e2e.test"
        ca_data=$(kubectl -n "${ns}" get secret "${ingress_ca}" -o jsonpath='{.data.tls\.crt}')
        printf '%s' "${ca_data}" | base64 -d > "${work}/ingress-ca.crt"
        ca_text=$(openssl x509 -in "${work}/ingress-ca.crt" -noout -text)
        printf '%s\n' "${ca_text}" | grep -A1 'Permitted:' | grep -qx ' *DNS:e2e.test' || fail "the cluster's CA is not constrained to e2e.test"
        printf '%s\n' "${ca_text}" | grep -q 'IP:0.0.0.0/0.0.0.0' || fail "the cluster's CA may vouch for IP addresses"
        printf '%s\n' "${ca_text}" | grep -q 'ASN1 OID: prime256v1' || fail "the cluster's CA's key is not ECDSA P-256"
        openssl x509 -in "${work}/ingress-ca.crt" -noout -checkend $((9 * 365 * 86400)) > /dev/null || fail "the cluster's CA runs out within nine years"
        marked=$(kubectl -n "${ns}" get cluster "${name}" -o json | jq '.metadata.annotations // {} | has("kubehenge.dev/certificates")')
        [ "${marked}" = true ] || fail "the Cluster is not marked as having certificates"
        # shellcheck disable=SC2310 # polled with set -e off, so a failed read is only a retry.
        ca_copied() { ca_copy=$(wl -n cert-manager get secret kubehenge-ingress-ca -o jsonpath='{.data.tls\.crt}' 2> /dev/null) && [ "${ca_copy}" = "${ca_data}" ]; }
        until_true 300 "the cluster's CA in the workload cluster" ca_copied
        until_true 600 "the default certificate issued" wl -n kube-system wait --for=condition=Ready certificate.cert-manager.io/kubehenge-ingress --timeout=10s
        default_certificate() {
            leaf=$(wl -n kube-system get secret kubehenge-ingress-tls -o jsonpath='{.data.tls\.crt}')
            leaf=$(printf '%s' "${leaf}" | base64 -d | openssl x509 -noout -text)
            sans=$(printf '%s\n' "${leaf}" | grep -A1 'Subject Alternative Name' | tail -n 1 | tr -d ' ' | tr ',' '\n' | LC_ALL=C sort | tr '\n' ' ')
            [ "${sans}" = 'DNS:*.e2e.test DNS:e2e.test ' ] || fail "the default certificate names ${sans}, not e2e.test and *.e2e.test"
            printf '%s\n' "${leaf}" | grep -q 'ASN1 OID: prime256v1' || fail "the default certificate's key is not ECDSA P-256"
        }
        default_certificate
        websecure_programmed() {
            wl -n kube-system get gateway traefik-gateway -o json 2> /dev/null | jq -e '
        any(.spec.listeners[]; .name == "websecure" and .port == 8443 and .protocol == "HTTPS" and .tls.mode == "Terminate" and
            any(.tls.certificateRefs[]; .name == "kubehenge-ingress-tls") and .allowedRoutes.namespaces.from == "All") and
        any(.status.listeners[]?; .name == "websecure" and
            any(.conditions[]; .type == "Programmed" and .status == "True") and any(.conditions[]; .type == "ResolvedRefs" and .status == "True"))' > /dev/null
        }
        until_true 300 "Traefik's Gateway serves HTTPS with the default certificate" websecure_programmed
        new_namespace wl e2e-certs
        agnhost_pod e2e-certs web netexec --http-port=8080
        wl -n e2e-certs expose pod web --port=80 --target-port=8080
        wl -n e2e-certs create ingress web --rule='web.e2e.test/*=web:80'
        wl -n e2e-certs apply -f - << 'EOF'
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata:
  name: web
spec:
  parentRefs:
    - name: traefik-gateway
      namespace: kube-system
      sectionName: websecure
  hostnames: [gateway.e2e.test]
  rules:
    - backendRefs:
        - name: web
          port: 80
EOF
        wl -n e2e-certs wait --for=condition=Ready pod/web --timeout=5m
        https_answers() {
            https_answer=$(curl -sS --fail --max-time 5 --cacert "$1" --resolve "$2:443:${endpoint_host}" "https://$2$3" 2> /dev/null) || return 1
            printf '%s' "${https_answer}" | grep -qiE "$4"
        }
        until_true 300 "an Ingress served over HTTPS with the default certificate" https_answers "${work}/ingress-ca.crt" web.e2e.test /hostname '^web$'
        until_true 300 "an HTTPRoute served over HTTPS with the default certificate" https_answers "${work}/ingress-ca.crt" gateway.e2e.test /hostname '^web$'
        measured "" control_plane_use "${work}/workload" certificates

        step "an ACME server, and a DNS server for its challenges"
        # renovate: datasource=docker depName=docker.io/internetsystemsconsortium/bind9
        bind_image=docker.io/internetsystemsconsortium/bind9:9.20@sha256:1b79cac9c1f83c459a0171dd62130f2b195807afa192e9b4287cb67f07b84aed
        # renovate: datasource=docker depName=ghcr.io/letsencrypt/pebble
        pebble_image=ghcr.io/letsencrypt/pebble:2.10.3@sha256:0c81f05db371f436c97fb894bd6d2ab8fc9c8e2ce40f8bef8a8e15941bcd75ef
        eab_key_id=e2e-eab
        eab_hmac=$(openssl rand -base64 32 | tr '+/' '-_' | tr -d '=\n')
        http01_zone=e2e-certs.svc.cluster.local
        http01_host=http01.${http01_zone}
        http01_headlamp=headlamp.${http01_zone}
        new_namespace wl e2e-acme
        wl -n e2e-acme apply -f - << 'EOF'
apiVersion: v1
kind: Service
metadata:
  name: dns
spec:
  selector:
    app: dns
  ports:
    - name: dns
      protocol: UDP
      port: 53
      targetPort: 5353
    - name: dns-tcp
      protocol: TCP
      port: 53
      targetPort: 5353
---
apiVersion: v1
kind: Service
metadata:
  name: pebble
spec:
  selector:
    app: pebble
  ports:
    - name: acme
      port: 14000
    - name: management
      port: 15000
EOF
        dns_ip=$(wl -n e2e-acme get service dns -o jsonpath='{.spec.clusterIP}')
        tsig=$(head -c 32 /dev/urandom | base64 -w0)
        mkdir -p "${work}/dns"
        cat > "${work}/dns/named.conf" << EOF
options {
    directory "/var/cache/bind";
    pid-file none;
    listen-on port 5353 { any; };
    listen-on-v6 { none; };
    recursion no;
    dnssec-validation no;
    allow-transfer { none; };
};
controls { };
key "e2e" {
    algorithm hmac-sha256;
    secret "${tsig}";
};
zone "e2e.test" {
    type primary;
    file "/var/lib/bind/e2e.test.zone";
    allow-update { key "e2e"; };
};
zone "${http01_zone}" {
    type primary;
    file "/var/lib/bind/http01.zone";
};
EOF
        cat > "${work}/dns/e2e.test.zone" << EOF
\$TTL 60
@ IN SOA ns hostmaster 1 60 60 600 60
@ IN NS ns
ns IN A ${dns_ip}
EOF
        cat > "${work}/dns/http01.zone" << EOF
\$TTL 60
@ IN SOA ns hostmaster 1 60 60 600 60
@ IN NS ns
ns IN A ${dns_ip}
${http01_host}. IN ${endpoint_record} ${endpoint}
${http01_headlamp}. IN ${endpoint_record} ${endpoint}
EOF
        wl -n e2e-acme create secret generic dns --from-file="${work}/dns"
        openssl req -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj /CN=pebble \
            -keyout "${work}/pebble.key" -out "${work}/pebble.csr" 2> /dev/null
        printf 'subjectAltName = DNS:pebble.e2e-acme.svc, DNS:pebble.e2e-acme.svc.cluster.local\nextendedKeyUsage = serverAuth\n' > "${work}/pebble.cnf"
        openssl x509 -req -in "${work}/pebble.csr" -CA "${work}/ca.crt" -CAkey "${work}/ca.key" -CAserial "${work}/ca.srl" \
            -days 1 -extfile "${work}/pebble.cnf" -out "${work}/pebble.crt" 2> /dev/null
        wl -n e2e-acme create secret tls pebble-tls --cert="${work}/pebble.crt" --key="${work}/pebble.key"
        wl -n e2e-acme apply -f - << EOF
apiVersion: v1
kind: ConfigMap
metadata:
  name: pebble
data:
  pebble.json: |
    {"pebble": {"listenAddress": "0.0.0.0:14000", "managementListenAddress": "0.0.0.0:15000",
      "certificate": "/tls/tls.crt", "privateKey": "/tls/tls.key", "httpPort": 80, "tlsPort": 443,
      "ocspResponderURL": "", "externalAccountBindingRequired": true,
      "externalAccountMACKeys": {"${eab_key_id}": "${eab_hmac}"}}}
---
apiVersion: v1
kind: Pod
metadata:
  name: dns
  labels:
    app: dns
spec:
  securityContext:
    runAsNonRoot: true
    runAsUser: 65532
    runAsGroup: 65532
    seccompProfile:
      type: RuntimeDefault
  containers:
    - name: named
      image: ${bind_image}
      command: [/bin/sh, -c, "cp /config/*.zone /var/lib/bind/ && exec /usr/sbin/named -g -c /config/named.conf"]
      ports:
        - containerPort: 5353
          protocol: UDP
        - containerPort: 5353
          protocol: TCP
      readinessProbe:
        tcpSocket:
          port: 5353
      resources:
        requests: {cpu: 10m, memory: 64Mi}
        limits: {memory: 256Mi}
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          drop: [ALL]
      volumeMounts:
        - name: config
          mountPath: /config
          readOnly: true
        - name: zones
          mountPath: /var/lib/bind
        - name: cache
          mountPath: /var/cache/bind
        - name: run
          mountPath: /run/named
  volumes:
    - name: config
      secret:
        secretName: dns
    - name: zones
      emptyDir: {}
    - name: cache
      emptyDir: {}
    - name: run
      emptyDir: {}
---
apiVersion: v1
kind: Pod
metadata:
  name: pebble
  labels:
    app: pebble
spec:
  securityContext:
    runAsNonRoot: true
    runAsUser: 65532
    runAsGroup: 65532
    seccompProfile:
      type: RuntimeDefault
  containers:
    - name: pebble
      image: ${pebble_image}
      args: [-config, /config/pebble.json, -dnsserver, "${dns_ip}:53"]
      env:
        # Validations at once and no nonces refused at random: the test is of the cluster, not of
        # an ACME client's patience.
        - name: PEBBLE_VA_NOSLEEP
          value: "1"
        - name: PEBBLE_WFE_NONCEREJECT
          value: "0"
      ports:
        - containerPort: 14000
        - containerPort: 15000
      readinessProbe:
        tcpSocket:
          port: 14000
      resources:
        requests: {cpu: 10m, memory: 32Mi}
        limits: {memory: 256Mi}
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          drop: [ALL]
      volumeMounts:
        - name: config
          mountPath: /config
          readOnly: true
        - name: tls
          mountPath: /tls
          readOnly: true
  volumes:
    - name: config
      configMap:
        name: pebble
    - name: tls
      secret:
        secretName: pebble-tls
EOF
        agnhost_pod e2e-acme client pause
        wl -n e2e-acme wait --for=condition=Ready pod/dns pod/pebble pod/client --timeout=5m
        # shellcheck disable=SC2310 # polled with set -e off, so a failed query is only a retry.
        dns_answers() {
            soa=$(wl -n e2e-acme exec client -- dig +short "@${dns_ip}" e2e.test SOA 2>&1) && [ -n "${soa}" ] && return
            printf 'dig: %s\n' "${soa:-no answer}" >&2
            return 1
        }
        until_true 60 "BIND answers for e2e.test" dns_answers
        acme_root() {
            # shellcheck disable=SC2310 # polled with set -e off, so a failed fetch is only a retry.
            wl -n e2e-acme exec -i client -- sh -c 'cat > /tmp/ca.crt && curl -sS --fail --max-time 5 --cacert /tmp/ca.crt https://pebble.e2e-acme.svc:15000/roots/0' \
                < "${work}/ca.crt" > "${work}/acme-root.crt" 2> /dev/null && grep -q 'BEGIN CERTIFICATE' "${work}/acme-root.crt"
        }
        until_true 120 "Pebble's root" acme_root
        acme_server=https://pebble.e2e-acme.svc:14000/dir
        ingress_tls() {
            wl -n "$1" get ingress -o json | jq -c --arg h "$2" '[.items[] | select(any(.spec.rules[]; .host == $h)) |
        {issuer: .metadata.annotations["cert-manager.io/cluster-issuer"], secrets: [.spec.tls[]?.secretName]}]'
        }

        step "certificates over ACME's DNS-01 challenge, with the cluster's own DNS credential"
        cluster_uid=$(kubectl -n "${ns}" get cluster "${name}" -o jsonpath='{.metadata.uid}')
        stored_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)
        kubectl -n "${ns}" apply -f - << EOF
apiVersion: v1
kind: Secret
metadata:
  name: ${name}.dns01
  labels:
    kubehenge.dev/user-credential: dns01
    kubehenge.dev/credential-cluster: ${name}
  annotations:
    kubehenge.dev/credential-set-by: e2e@pve
    kubehenge.dev/credential-set-at: "${stored_at}"
  ownerReferences:
    - apiVersion: cluster.x-k8s.io/v1beta2
      kind: Cluster
      name: ${name}
      uid: ${cluster_uid}
type: kubehenge.dev/user-credential
stringData:
  token: "${tsig}"
---
apiVersion: v1
kind: Secret
metadata:
  name: ${name}.acme-eab
  labels:
    kubehenge.dev/user-credential: acme-eab
    kubehenge.dev/credential-cluster: ${name}
  annotations:
    kubehenge.dev/credential-set-by: e2e@pve
    kubehenge.dev/credential-set-at: "${stored_at}"
  ownerReferences:
    - apiVersion: cluster.x-k8s.io/v1beta2
      kind: Cluster
      name: ${name}
      uid: ${cluster_uid}
type: kubehenge.dev/user-credential
stringData:
  hmacKey: "${eab_hmac}"
EOF
        webhook_retried kubectl -n "${ns}" annotate cluster "${name}" --overwrite "kubehenge.dev/credentials-stored-at=${stored_at}"
        dns01=$(jq -cn --arg s "${acme_server}" --rawfile ca "${work}/ca.crt" --arg d "${dns_ip}:53" --arg k "${eab_key_id}" '{enabled: true, issuer: "acme-dns01", domain: "e2e.test",
    acme: {server: $s, caBundle: $ca, externalAccountBinding: {keyID: $k}}, dns01: {provider: "rfc2136", nameservers: [$d], rfc2136: {nameserver: $d, tsigKeyName: "e2e", tsigAlgorithm: "HMACSHA256"}}}')
        set_variable certificates "${dns01}"
        set_variable headlamp '{"enabled":true,"hostname":"headlamp.apps.e2e.test"}'
        set_variable monitoring '{"enabled":true,"hostname":"grafana.e2e.test"}'
        # shellcheck disable=SC2310 # polled with set -e off, so a failed read is only a retry.
        dns01_copied() {
            dns01_token=$(wl -n cert-manager get secret kubehenge-dns01 -o jsonpath='{.data.token}' 2> /dev/null) &&
                dns01_token=$(printf '%s' "${dns01_token}" | base64 -d) && [ "${dns01_token}" = "${tsig}" ]
        }
        until_true 300 "the cluster's DNS credential in the workload cluster" dns01_copied
        # shellcheck disable=SC2310 # polled with set -e off, so a failed read is only a retry.
        eab_copied() {
            eab_copy=$(wl -n cert-manager get secret kubehenge-acme-eab -o jsonpath='{.data.hmacKey}' 2> /dev/null) &&
                eab_copy=$(printf '%s' "${eab_copy}" | base64 -d) && [ "${eab_copy}" = "${eab_hmac}" ]
        }
        until_true 300 "the cluster's binding key in the workload cluster" eab_copied
        # shellcheck disable=SC2310 # polled with set -e off, so a failed read is only a retry.
        issuer_binds() {
            wl get clusterissuer.cert-manager.io/kubehenge-ingress -o json 2> /dev/null |
                jq -e --arg k "${eab_key_id}" '.spec.acme.externalAccountBinding == {keyID: $k, keySecretRef: {name: "kubehenge-acme-eab", key: "hmacKey"}}' > /dev/null
        }
        until_true 300 "the issuer binds its ACME account with the key ID and the copied key" issuer_binds
        recursive() {
            wl -n cert-manager get deployment cert-manager -o json 2> /dev/null |
                jq -e --arg a "--dns01-recursive-nameservers=${dns_ip}:53" '.spec.template.spec.containers[0].args | index($a) and index("--dns01-recursive-nameservers-only=true")' > /dev/null
        }
        until_true 300 "cert-manager checks its records at BIND" recursive
        wl -n cert-manager rollout status deployment/cert-manager --timeout=5m
        until_true 900 "an Ingress served over HTTPS with the default certificate from the ACME server" \
            https_answers "${work}/acme-root.crt" web.e2e.test /hostname '^web$'
        until_true 120 "an HTTPRoute served over HTTPS with the default certificate from the ACME server" \
            https_answers "${work}/acme-root.crt" gateway.e2e.test /hostname '^web$'
        default_certificate
        wl -n cert-manager get secret kubehenge-ingress-acme > /dev/null
        until_true 900 "Headlamp served at a name of its own, with a certificate of its own" https_answers "${work}/acme-root.crt" headlamp.apps.e2e.test / '<html'
        headlamp_tls=$(ingress_tls headlamp headlamp.apps.e2e.test)
        [ "${headlamp_tls}" = '[{"issuer":"kubehenge-ingress","secrets":["headlamp-tls"]}]' ] ||
            fail "Headlamp's Ingress asks for ${headlamp_tls}, not its own certificate from kubehenge-ingress"
        until_true 600 "Grafana served with the default certificate" https_answers "${work}/acme-root.crt" grafana.e2e.test /api/health '"database"'
        grafana_tls=$(ingress_tls monitoring grafana.e2e.test)
        printf '%s' "${grafana_tls}" | jq -e 'length == 1 and .[0].issuer == null' > /dev/null ||
            fail "Grafana's Ingress asks for a certificate of its own, which the default one makes needless: ${grafana_tls}"

        step "certificates over ACME's HTTP-01 challenge, through Traefik's Ingress"
        for http01_service in http01 headlamp; do
            wl -n e2e-certs apply -f - << EOF
apiVersion: v1
kind: Service
metadata:
  name: ${http01_service}
spec:
  clusterIP: None
  ports:
    - name: http
      port: 80
---
apiVersion: discovery.k8s.io/v1
kind: EndpointSlice
metadata:
  name: ${http01_service}
  labels:
    kubernetes.io/service-name: ${http01_service}
    endpointslice.kubernetes.io/managed-by: e2e.kubehenge.dev
addressType: ${endpoint_family}
ports:
  - name: http
    port: 80
    protocol: TCP
endpoints:
  - addresses: ["${endpoint}"]
EOF
        done
        # shellcheck disable=SC2310 # polled with set -e off, so a failed query is only a retry.
        http01_resolved() {
            http01_cluster=$(wl -n e2e-acme exec client -- dig +short "$1" "${endpoint_record}" 2>&1) &&
                http01_bind=$(wl -n e2e-acme exec client -- dig +short "@${dns_ip}" "$1" "${endpoint_record}" 2>&1) &&
                [ "${http01_cluster}" = "${endpoint}" ] && [ "${http01_bind}" = "${endpoint}" ]
        }
        until_true 60 "${http01_host} resolved to the API address" http01_resolved "${http01_host}"
        until_true 60 "${http01_headlamp} resolved to the API address" http01_resolved "${http01_headlamp}"
        # shellcheck disable=SC2310 # polled with set -e off, so a failed request is only a retry.
        http01_reached() {
            http01_status=$(wl -n e2e-acme exec client -- curl -sS -o /dev/null -w '%{http_code}' --max-time 5 "http://${http01_host}/" 2> /dev/null) &&
                [ "${http01_status}" != 000 ]
        }
        until_true 60 "Traefik reached from a pod at ${http01_host} on port 80" http01_reached
        http01=$(jq -cn --arg s "${acme_server}" --rawfile ca "${work}/ca.crt" --arg k "${eab_key_id}" '{enabled: true, issuer: "acme-http01", acme: {server: $s, caBundle: $ca, externalAccountBinding: {keyID: $k}}}')
        set_variable certificates "${http01}"
        set_variable headlamp "{\"enabled\":true,\"hostname\":\"${http01_headlamp}\"}"
        set_variable monitoring '{"enabled":true}'
        until_true 300 "the default certificate removed" absent wl -n kube-system get certificate.cert-manager.io/kubehenge-ingress
        until_true 300 "its Secret removed with it" absent wl -n kube-system get secret/kubehenge-ingress-tls
        until_true 300 "the DNS credential removed from the workload cluster" absent wl -n cert-manager get secret/kubehenge-dns01
        websecure_gone() { wl -n kube-system get gateway traefik-gateway -o json | jq -e 'all(.spec.listeners[]; .name != "websecure")' > /dev/null; }
        until_true 300 "the Gateway's HTTPS listener removed with the default certificate" websecure_gone
        wl -n e2e-certs apply -f - << EOF
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: http01
  annotations:
    kubernetes.io/tls-acme: "true"
    traefik.ingress.kubernetes.io/router.entrypoints: websecure
spec:
  tls:
    - hosts: [${http01_host}]
      secretName: http01-tls
  rules:
    - host: ${http01_host}
      http:
        paths:
          - path: /
            pathType: Prefix
            backend:
              service:
                name: web
                port:
                  number: 80
EOF
        until_true 900 "an Ingress served with its own certificate over HTTP-01" https_answers "${work}/acme-root.crt" "${http01_host}" /hostname '^web$'
        until_true 900 "Headlamp served with its own certificate over HTTP-01" https_answers "${work}/acme-root.crt" "${http01_headlamp}" / '<html'
        headlamp_tls=$(ingress_tls headlamp "${http01_headlamp}")
        [ "${headlamp_tls}" = '[{"issuer":"kubehenge-ingress","secrets":["headlamp-tls"]}]' ] ||
            fail "Headlamp's Ingress asks for ${headlamp_tls}, not its own certificate from kubehenge-ingress"
    fi

    if on argocd; then
        step "GitOps with Flux, then Argo CD, from a Git server in the cluster through a deploy key"
        ssh-keygen -q -t ed25519 -N '' -C '' -f "${work}/git-host"
        git_host=gitea.e2e-git.svc.cluster.local
        known_hosts="[${git_host}]:2222 $(cut -d' ' -f1,2 "${work}/git-host.pub")"
        git_password=$(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')
        new_namespace wl e2e-git
        wl -n e2e-git create secret generic gitea-host-key --from-file=host="${work}/git-host"
        wl -n e2e-git apply -f - << EOF
apiVersion: apps/v1
kind: Deployment
metadata:
  name: gitea
spec:
  selector:
    matchLabels: {app: gitea}
  template:
    metadata:
      labels: {app: gitea}
    spec:
      securityContext:
        runAsNonRoot: true
        runAsUser: 1000
        runAsGroup: 1000
        fsGroup: 1000
        seccompProfile: {type: RuntimeDefault}
      containers:
        - name: gitea
          image: ${gitea}
          env:
            - {name: GITEA__security__INSTALL_LOCK, value: "true"}
            - {name: GITEA__service__DISABLE_REGISTRATION, value: "true"}
            - {name: GITEA__server__SSH_SERVER_HOST_KEYS, value: /etc/gitea-host-key/host}
            - {name: GITEA__server__ROOT_URL, value: "http://${git_host}:3000/"}
          ports:
            - {name: http, containerPort: 3000}
            - {name: ssh, containerPort: 2222}
          readinessProbe:
            httpGet: {path: /api/healthz, port: http}
          # A pod without requests is best-effort, and Talos's OOM controller kills those first when the
          # 2 GiB worker fills up as the add-ons install. Gitea holds about 100 MiB and peaks near
          # 135 MiB, and the worker is sized for this request (worker_memory_for, common.sh).
          resources:
            requests: {cpu: 100m, memory: ${gitea_request_mib}Mi}
            limits: {memory: 512Mi}
          securityContext:
            allowPrivilegeEscalation: false
            capabilities: {drop: [ALL]}
          volumeMounts:
            - {name: data, mountPath: /var/lib/gitea}
            - {name: config, mountPath: /etc/gitea}
            - {name: host-key, mountPath: /etc/gitea-host-key, readOnly: true}
      volumes:
        - {name: data, emptyDir: {}}
        - {name: config, emptyDir: {}}
        - {name: host-key, secret: {secretName: gitea-host-key}}
---
apiVersion: v1
kind: Service
metadata:
  name: gitea
spec:
  selector: {app: gitea}
  ports:
    - {name: http, port: 3000, targetPort: http}
    - {name: ssh, port: 2222, targetPort: ssh}
EOF
        wl -n e2e-git rollout status deployment/gitea --timeout=5m
        wl -n e2e-git exec deployment/gitea -- gitea admin user create --username e2e --password "${git_password}" \
            --email e2e@example.org --admin --must-change-password=false
        agnhost_pod e2e-git client pause
        wl -n e2e-git wait --for=condition=Ready pod/client --timeout=5m
        git_api() {
            git_method=$1 git_path=$2
            shift 2
            KUBECONFIG=${work}/workload kubectl -n e2e-git exec client -- curl -sS --fail --max-time 10 -u "e2e:${git_password}" \
                -H 'Content-Type: application/json' -X "${git_method}" "$@" "http://gitea:3000/api/v1/${git_path}"
        }
        manifest() {
            printf 'apiVersion: v1\nkind: Namespace\nmetadata:\n  name: e2e-gitops\n---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: synced\n  namespace: e2e-gitops\ndata:\n  revision: "%s"\n' "$1" | base64 -w0
        }
        contents=repos/e2e/clusters/contents/apps/cluster.yaml
        git_api POST user/repos -d '{"name":"clusters","private":true,"auto_init":true,"default_branch":"main"}' > /dev/null
        git_file=$(manifest one)
        git_request=$(jq -cn --arg c "${git_file}" '{content: $c, branch: "main", message: "one"}')
        git_api POST "${contents}" -d "${git_request}" > /dev/null
        push() { until_true 120 "commit ${1} pushed to the Git server" pushed "$1"; }
        pushed() {
            # shellcheck disable=SC2310 # polled with set -e off, so a failed call is only a retry.
            git_current=$(git_api GET "${contents}") || return 1
            git_file=$(manifest "$1")
            git_now=$(printf '%s' "${git_current}" | jq -r '.content // "" | gsub("\\s"; "")')
            [ "${git_now}" != "${git_file}" ] || return 0
            git_request=$(printf '%s' "${git_current}" | jq -c --arg c "${git_file}" --arg m "$1" '{content: $c, sha: .sha, branch: "main", message: $m}')
            git_api PUT "${contents}" -d "${git_request}" > /dev/null
        }
        synced() {
            # shellcheck disable=SC2310 # wl wraps one kubectl call; a missing ConfigMap is only a retry.
            synced_revision=$(wl -n e2e-gitops get configmap synced -o jsonpath='{.data.revision}' 2> /dev/null) || return 1
            [ "${synced_revision}" = "$1" ]
        }
        gitops_value() {
            jq -cn --arg url "ssh://git@${git_host}:2222/e2e/clusters.git" --arg hosts "${known_hosts}" --arg engine "$1" --argjson on "$2" \
                '{enabled: $on, engine: $engine, auth: "deployKey", repository: {url: $url, revision: "main", path: "apps"}, knownHosts: $hosts, signIn: {clientSecret: "none"}}'
        }
        gitops=$(gitops_value flux true)
        set_variable gitops "${gitops}"
        deploy_key() {
            encoded_key=$(kubectl -n "${ns}" get secret "${name}-gitops" -o jsonpath='{.data.identity\.pub}' 2> /dev/null) || return 1
            [ -n "${encoded_key}" ] && printf '%s' "${encoded_key}" | base64 -d
        }
        has_deploy_key() { deploy_key > /dev/null; }
        until_true 300 "the cluster's deploy key made" has_deploy_key
        public_key=$(deploy_key)
        git_request=$(jq -cn --arg k "${public_key}" '{title: "kubehenge", key: $k, read_only: true}')
        git_api POST repos/e2e/clusters/keys -d "${git_request}" > /dev/null
        until_true 600 "Flux installed by its operator" flux_ready "${work}/workload"
        until_true 600 "Flux syncs the repository" synced one
        push two
        until_true 300 "Flux syncs a new commit" synced two
        measured "" control_plane_use "${work}/workload" flux
        pod_security=$(wl label --dry-run=server --overwrite namespace flux-system pod-security.kubernetes.io/enforce=restricted 2>&1)
        case ${pod_security} in
            *violate*) fail "Flux's pods do not meet Pod Security's restricted level: ${pod_security}" ;;
            *) ;;
        esac

        gitops=$(gitops_value argocd true)
        set_variable gitops "${gitops}"
        until_true 600 "Flux uninstalled" absent wl get crd kustomizations.kustomize.toolkit.fluxcd.io
        until_true 600 "the Flux Operator removed" absent wl -n flux-system get deployment/flux-operator
        # shellcheck disable=SC2310 # each answers the check.
        absent wl -n flux-system get secret/kubehenge-gitops || fail "Flux's copy of the deploy key outlives Flux"
        # shellcheck disable=SC2310 # each answers the check.
        synced two || fail "what Flux synced went with it"
        until_true 900 "Argo CD available" wl -n argocd wait --for=condition=Available deployment/argocd-server deployment/argocd-repo-server --timeout=10s
        until_true 300 "Argo CD's application controller ready" wl -n argocd rollout status statefulset/argocd-application-controller --timeout=10s
        push three
        until_true 600 "Argo CD syncs a new commit" synced three
        app_settled() {
            # shellcheck disable=SC2310 # wl wraps one kubectl call; a failed read is only a retry.
            app_status=$(wl -n argocd get application kubehenge -o jsonpath='{.status.sync.status} {.status.health.status}') || return 1
            [ "${app_status}" = "Synced Healthy" ]
        }
        until_true 120 "Argo CD's application synced and healthy" app_settled
        admin=$(wl -n argocd get configmap argocd-cm -o jsonpath='{.data.admin\.enabled}')
        [ "${admin}" = false ] || fail "Argo CD's built-in admin is enabled"
        pod_security=$(wl label --dry-run=server --overwrite namespace argocd pod-security.kubernetes.io/enforce=restricted 2>&1)
        case ${pod_security} in
            *violate*) fail "Argo CD's pods do not meet Pod Security's restricted level: ${pod_security}" ;;
            *) ;;
        esac
        measured "" control_plane_use "${work}/workload" argocd
    fi

    step "the run's add-ons at once, with nothing restarted"
    restarts_since "while the add-ons were installed"
    measured "memory with every add-on on" pod_memory "${work}/workload"
    measured "CPU requested with every add-on on" pod_cpu "${work}/workload"

    if [ "${cni}" = calico ]; then
        step "Calico's operator still reconciles, with the run's add-ons' policies on"
        calico_healthy() {
            wl get tigerastatus calico -o json | jq -e '[.status.conditions[] | {(.type): .status}] | add | .Available == "True" and .Degraded == "False"' > /dev/null
        }
        until_true 300 "Calico available and not degraded" calico_healthy
    fi

    step "every add-on's image named by digest"
    releases=$(kubectl -n "${ns}" get helmreleaseproxies -l "cluster.x-k8s.io/cluster-name=${name}" -o json | jq -c '[.items[].spec.releaseName]')
    rke2_calico=false
    [ "${distribution}" = rke2 ] && [ "${cni}" = calico ] && rke2_calico=true
    images=$(wl get pods -A -o json | jq -r --argjson rke2_calico "${rke2_calico}" '.items[] | select(.metadata.namespace != "kube-system") | .metadata as $m |
        (.spec.initContainers // [])[], .spec.containers[] |
        select(($rke2_calico and ($m.namespace == "tigera-operator" or $m.namespace == "calico-system") and (.image | startswith("docker.io/rancher/mirrored-calico-"))) | not) |
        "\($m.namespace)/\($m.name) \(.image)"')
    system_images=$(wl -n kube-system get deployments,daemonsets,statefulsets -o json | jq -r --argjson r "${releases}" '.items[] |
        select(.metadata.annotations["meta.helm.sh/release-name"] as $n | $r | index($n)) | .metadata as $m |
        (.spec.template.spec.initContainers // [])[], .spec.template.spec.containers[] | "kube-system/\($m.name) \(.image)"')
    unpinned=$(printf '%s\n%s\n' "${images}" "${system_images}" | grep -v -e '@sha256:[0-9a-f]\{64\}$' -e '^$' | sort -u)
    [ -z "${unpinned}" ] || fail "images named without a digest (pod, image): ${unpinned}"

    step "no pod of the add-ons falls short of Pod Security's restricted level"
    exempt=$(sed -n '/^podSecurityExempt:/,/^$/s/^  [a-zA-Z0-9]*: \[\(.*\)\]$/\1/p' "$(dirname "$0")/../../charts/kubehenge/values.yaml" | tr -d ',')
    # shellcheck disable=SC2086 # one argument per namespace.
    check_restricted_pods "${work}/workload" ${exempt}
fi

if [ "${distribution}" = talos ]; then
    with_addons=", with ${addons} on"
    [ -n "${addons}" ] || with_addons=
    step "Talos upgraded in place to ${talos_to}, node by node${with_addons}"
    machine_names() { kubectl -n "${ns}" get machines -l "cluster.x-k8s.io/cluster-name=${name}" -o json | jq -c '[.items[].metadata.name] | sort'; }
    talos_machines_before=$(machine_names)
    talos_since=$(date -u +%Y-%m-%dT%H:%M:%SZ)
    talos_cordoned=' '
    set_variable talosVersion "\"${talos_to}\""
    talos_upgraded() {
        # shellcheck disable=SC2310 # polled with set -e off, so a failed read is only a retry.
        talos_cluster=$(kubectl -n "${ns}" get "cluster/${name}" -o json) || return 1
        talos_failed=$(printf '%s' "${talos_cluster}" | jq -r '.metadata.annotations["kubehenge.dev/talos-upgrade-failed"] // ""')
        [ -z "${talos_failed}" ] || fail "a node's Talos upgrade failed: ${talos_failed}"
        # shellcheck disable=SC2310 # polled with set -e off, so a failed read is only a retry.
        if talos_nodes=$(wl get nodes -o json 2> /dev/null); then
            for talos_node in $(printf '%s' "${talos_nodes}" | jq -r '.items[] | select(.spec.unschedulable == true) | .metadata.name'); do
                case ${talos_cordoned} in
                    *" ${talos_node} "*) ;;
                    *) talos_cordoned="${talos_cordoned}${talos_node} " ;;
                esac
            done
        fi
        printf '%s' "${talos_cluster}" | jq -e '.metadata.annotations["kubehenge.dev/talos-upgrading"] == null' > /dev/null || return 1
        machines_on_talos "${talos_to}"
    }
    until_true 2700 "every node on Talos ${talos_to}" talos_upgraded
    talos_machines_after=$(machine_names)
    [ "${talos_machines_after}" = "${talos_machines_before}" ] ||
        fail "the machines ${talos_machines_before} were replaced by ${talos_machines_after}, not upgraded in place"
    talos_last=$(talos_annotation talos-upgraded)
    case ${talos_last} in
        *" to ${talos_to} at "*) ;;
        *) fail "kubehenge.dev/talos-upgraded records '${talos_last}', not an upgrade to ${talos_to}" ;;
    esac
    talos_events=$(kubectl -n "${ns}" get events -o json |
        jq -r --arg s "${talos_since}" '.items[] | select((.lastTimestamp // .eventTime // "") >= $s) | select(.reason == "TalosDrained" or .reason == "TalosDrain") | "\(.reason) \(.message)"')
    talos_undrained=$(printf '%s\n' "${talos_events}" | sed -n 's/^TalosDrain //p')
    [ -z "${talos_undrained}" ] || fail "a node rebooted without its pods moved: ${talos_undrained}"
    for talos_node in $(wl get nodes -o jsonpath='{.items[*].metadata.name}'); do
        case "${talos_events}" in
            *"TalosDrained node ${talos_node} drained"*) ;;
            *) fail "node ${talos_node} was upgraded without being drained (seen cordoned: ${talos_cordoned})" ;;
        esac
    done
    cordoned=$(wl get nodes -o json | jq -r '[.items[] | select(.spec.unschedulable == true) | .metadata.name] | join(" ")')
    [ -z "${cordoned}" ] || fail "nodes left cordoned after their upgrade: ${cordoned}"
    datacenter_firewall 1
    first_talos_address=$(talos_addresses | head -n 1)
    [ -n "${first_talos_address}" ] || fail "no machine has an address"
    until_true 120 "the firewall drops trustd's port from the runner" trustd_dropped "${first_talos_address}"
    for address in $(talos_addresses); do
        # shellcheck disable=SC2310 # a node that does not answer fails the step.
        release=$(talos_release "${address}") || fail "the Talos API of ${address} does not answer"
        [ "${release}" = "${talos_to}" ] || fail "the Talos API of ${address} reports '${release}', not ${talos_to}"
    done
    datacenter_firewall "${datacenter_before}"
    talos_image=$(talos_annotation talos-image)
    [ "${talos_image}" = "${talos_from}" ] || fail "new machines boot Talos '${talos_image}' before a Kubernetes upgrade, not ${talos_from}"
    releases_deployed() {
        # shellcheck disable=SC2310 # polled with set -e off, so a failed read is only a retry.
        proxies=$(kubectl -n "${ns}" get helmreleaseproxies -l "cluster.x-k8s.io/cluster-name=${name}" -o json) || return 1
        printf '%s' "${proxies}" | jq -e '.items | length > 0 and all(.status.status == "deployed" and
            any(.status.conditions[]?; .type == "Ready" and .status == "True"))' > /dev/null
    }
    workloads_ready() {
        # shellcheck disable=SC2310 # polled with set -e off, so a failed read is only a retry.
        workloads=$(wl get deployments,statefulsets,daemonsets -A -o json) || return 1
        printf '%s' "${workloads}" | jq -e '.items | all(if .kind == "DaemonSet"
            then (.status.numberReady // 0) == .status.desiredNumberScheduled
            else (.status.readyReplicas // 0) == (.spec.replicas // 1) end)' > /dev/null
    }
    until_true 900 "every add-on's release deployed after the upgrade" releases_deployed
    until_true 900 "every workload ready after the upgrade" workloads_ready
    # shellcheck disable=SC2310 # on only reads a list.
    if on monitoring; then
        until_true 600 "monitoring reaches every component after the upgrade" all_up
    fi
    wl get nodes -o wide
fi

# shellcheck disable=SC2310 # on only reads a list.
if [ -n "${addons}" ]; then
    step "the run's add-ons switched off at once"
    control_plane_record "${work}/workload" &
    recorder_pid=$!
    ! on headlamp || set_variable headlamp '{"enabled":false}'
    if on logs; then
        # shellcheck disable=SC2310 # the refusal is the answer looked for.
        set_variable monitoring '{"enabled":false}' > /dev/null 2>&1 && fail "monitoring was switched off under logs"
        kill "${grafana_pid}" 2> /dev/null || true
        grafana_pid=
        set_variable logs '{"enabled":false,"collector":"node","retentionDays":7,"sizeGiB":10}'
    fi
    ! on monitoring || set_variable monitoring '{"enabled":false}'
    ! on kyverno || set_variable podSecurity '{"admission":"restricted","kyverno":"off"}'
    ! on istio || set_variable istio '{"enabled":false}'
    ! on backups || set_variable backups "{\"enabled\":false,\"target\":\"${KUBEHENGE_E2E_BACKUP_TARGET}\"}"
    ! on certManager || set_variable certificates '{"enabled":false}'
    if on argocd; then
        gitops=$(gitops_value argocd false)
        set_variable gitops "${gitops}"
    fi
    if on headlamp; then
        until_true 600 "Headlamp removed" absent wl -n headlamp get deployment/headlamp
    fi
    if on logs; then
        until_true 600 "Loki removed" absent wl -n logging get statefulset/loki
        until_true 300 "Alloy removed" absent wl -n logging get deployment/alloy
        until_true 300 "Alloy removed from the nodes" absent wl -n logging-node get daemonset/alloy-node
        # shellcheck disable=SC2310 # a volume that cannot be read fails the step.
        wl -n logging get pvc/loki-storage > /dev/null || fail "Loki's volume went with logs"
    fi
    if on monitoring; then
        until_true 900 "monitoring removed" absent wl -n monitoring get "${prometheus}"
        until_true 300 "metrics proxies removed" absent wl -n kube-system get daemonset/kubehenge-etcd-metrics
    fi
    if on kyverno; then
        until_true 900 "Kyverno removed" absent wl -n kyverno get deployment/kyverno-admission-controller
        # shellcheck disable=SC2310 # the admission is the answer looked for.
        privileged_pod e2e-privileged > /dev/null || fail "Kyverno's policies outlive Kyverno"
        wl delete namespace e2e-privileged --wait --timeout=5m
    fi
    if on istio; then
        until_true 900 "Istio removed" absent wl -n istio-node get daemonset/ztunnel
        until_true 300 "istiod removed" absent wl -n istio-system get deployment/istiod
        enrolled=$(wl get namespace e2e-mesh -o jsonpath='{.metadata.labels.istio\.io/dataplane-mode}')
        [ -z "${enrolled}" ] || fail "e2e-mesh is still enrolled in a mesh that has gone"
        until_true 120 "a client outside the old mesh reaches the server" fetches e2e-plain
        until_true 60 "a client in the old mesh reaches the server" fetches e2e-mesh
        wl delete namespace e2e-mesh e2e-plain --wait --timeout=5m
    fi
    if on backups; then
        until_true 900 "Velero removed" absent wl get namespace velero
        crds=$(wl get customresourcedefinitions -o name)
        velero_crds=$(printf '%s\n' "${crds}" | grep '\.velero\.io$' || true)
        [ -z "${velero_crds}" ] || fail "Velero's resource definitions outlive it: ${velero_crds}"
        until_true 300 "the interface's identities in the cluster removed" absent kubectl -n "${ns}" get secret "${name}-backups"
        # shellcheck disable=SC2310 # absent's answer is what is checked.
        absent kubectl -n "${ns}" get secret "${name}-restores" || fail "the restores identity outlives backups"
        kubectl -n "${ns}" get secret "${name}-backup-keys" > /dev/null || fail "the backup keys went with Velero"
        # shellcheck disable=SC2310 # a failed read fails the test with the reason.
        s3 -o /dev/null "${tarball}" -H 'x-amz-server-side-encryption-customer-algorithm: AES256' \
            -H "x-amz-server-side-encryption-customer-key: ${sse_key}" -H "x-amz-server-side-encryption-customer-key-MD5: ${sse_md5}" ||
            fail "the backup went from the store with Velero"
    fi
    kill "${recorder_pid}" 2> /dev/null || true
    recorder_pid=
    seaweedfs_stop "${s3_pid}"
    s3_pid=
    if on certManager; then
        removed() {
            # shellcheck disable=SC2310 # the absence is the answer looked for.
            absent "$@" && return
            removed_out=$("$@" -o name 2>&1) && return 1
            case ${removed_out} in
                *"the server doesn't have a resource type"*) ;;
                *) return 1 ;;
            esac
        }
        until_true 300 "the certificates' issuer removed" removed wl get clusterissuers.cert-manager.io/kubehenge-ingress
        until_true 300 "the default certificate removed" removed wl -n kube-system get certificates.cert-manager.io/kubehenge-ingress
        until_true 300 "the DNS credential removed from the workload cluster" absent wl -n cert-manager get secret/kubehenge-dns01
        # shellcheck disable=SC2310 # polled with set -e off, so a failed read is only a retry.
        unmarked() {
            marked=$(kubectl -n "${ns}" get cluster "${name}" -o json | jq '.metadata.annotations // {} | has("kubehenge.dev/certificates")') &&
                [ "${marked}" = false ]
        }
        until_true 300 "the Cluster no longer marked as having certificates" unmarked
        until_true 900 "cert-manager removed, with nothing left that needs it" absent wl -n cert-manager get deployment/cert-manager
        kubectl -n "${ns}" get secret "${ingress_ca}" > /dev/null || fail "the cluster's CA went with its certificates"
        wl delete namespace e2e-certs e2e-acme --wait --timeout=5m
    fi
    if on argocd; then
        until_true 600 "Argo CD removed" absent wl -n argocd get deployment/argocd-server
        until_true 300 "Argo CD's CRDs removed" absent wl get crd applications.argoproj.io
        # shellcheck disable=SC2310 # each answers the check.
        absent wl -n argocd get secret/kubehenge-repository || fail "Argo CD's copy of the deploy key outlives Argo CD"
        # shellcheck disable=SC2310 # each answers the check.
        synced three || fail "what Argo CD synced went with it"
        wl delete namespace e2e-gitops e2e-git --wait --timeout=5m
    fi
fi

behind_proxy=false
case ${KUBEHENGE_E2E_EGRESS:-} in proxy*) behind_proxy=true ;; *) ;; esac
change_site_settings() {
    [ -n "${KUBEHENGE_E2E_REGISTRY:-}" ] || return 0
    step "a registry mirror added to the running cluster"
    mirrored=$(wl -n kube-system get pods -o json |
        jq -r '[.items[].spec.initContainers[]? | select(.name == "kubehenge-csi-proxy") | .image][0] // empty | sub("^[^/]*"; "mirror.e2e.invalid")')
    [ -n "${mirrored}" ] || fail "no kubehenge-csi-proxy image to pull through the mirror"
    site_machines() { kubectl -n "${ns}" get machines -l "cluster.x-k8s.io/cluster-name=${name}" -o json; }
    site_before=$(site_machines | jq -r '[.items[].metadata.name] | join(" ")')
    site_count=$(printf '%s' "${site_before}" | wc -w)
    webhook_retried kubectl -n "${ns}" patch "cluster/${name}" --type=merge -p '{"spec":{"paused":true}}'
    set_variable registryMirrors "$(jq -cn --arg e "http://${KUBEHENGE_E2E_REGISTRY}" \
        '[{registry: "ghcr.io", endpoints: [$e]}, {registry: "mirror.e2e.invalid", endpoints: [$e]}]')"
    if [ "${behind_proxy}" = true ]; then
        set_variable egressProxy '{"noProxy":["added.e2e.invalid"]}'
    fi
    webhook_retried kubectl -n "${ns}" patch "cluster/${name}" --type=merge -p '{"spec":{"paused":false}}'
    site_replaced() {
        # shellcheck disable=SC2310 # polled with set -e off, so a failed read is only a retry.
        machines=$(site_machines) || return 1
        printf '%s' "${machines}" | jq -e --arg old " ${site_before} " --argjson n "${site_count}" '(.items | length) == $n and
            all(.items[]; .metadata.name as $m | .metadata.deletionTimestamp == null and .status.phase == "Running" and
                ($old | contains(" " + $m + " ") | not))' > /dev/null
    }
    until_true 2700 "every machine replaced for the new mirror" site_replaced
    if [ "${distribution}" = talos ]; then
        until_true 2700 "every node on Talos ${talos_to}" talos_upgraded
    fi
    kubectl -n "${ns}" wait --for=condition=RollingOut=False "cluster/${name}" --timeout=20m
    kubectl -n "${ns}" wait --for=condition=Available "cluster/${name}" --timeout=20m
    site_ready() {
        wl get nodes -o json | jq -e --argjson n "${site_count}" '(.items | length) == $n and
            all(.items[]; any(.status.conditions[]; .type == "Ready" and .status == "True"))' > /dev/null
    }
    until_true 900 "every new node ready" site_ready
    new_namespace wl e2e-mirror
    wl -n e2e-mirror run pulled --image="${mirrored}" --restart=Never --override-type=strategic \
        --overrides='{"apiVersion":"v1","spec":{"securityContext":{"runAsNonRoot":true,"runAsUser":65532,"seccompProfile":{"type":"RuntimeDefault"}},"containers":[{"name":"pulled","securityContext":{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]}}}]}}'
    image_pulled() {
        wl -n e2e-mirror get pod pulled -o json | jq -e '(.status.containerStatuses[0].imageID // "") != ""' > /dev/null
    }
    until_true 300 "a new pod's image pulled through the new mirror" image_pulled
    wl delete namespace e2e-mirror --wait=false
    # Talos's nodes have no guest agent shell to look with.
    if [ "${behind_proxy}" = true ] && [ "${distribution}" != talos ]; then
        for site_machine in $(site_machines | jq -r '.items[].metadata.name'); do
            # shellcheck disable=SC2310 # a failed command is what the test fails on.
            on_machines "${site_machine}" 'grep -rqs added.e2e.invalid /etc' ||
                fail "${site_machine} lacks the new proxy exception"
        done
    fi
}

if [ "${replaces_machines}" = true ]; then
    step "the load balancer switched off"
    servers=$(kubectl -n "${ns}" get machines -l cluster.x-k8s.io/control-plane -o jsonpath='{.items[*].metadata.name}')
    set_variable loadBalancer "{\"enabled\":false,\"implementation\":\"${load_balancer}\",\"addresses\":${load_balancer_addresses}}"
    case ${load_balancer} in
        kube-vip)
            until_true 600 "kube-vip's Service announcer removed" absent wl -n kube-system get daemonset/kube-vip
            until_true 300 "kube-vip's cloud provider removed" absent wl -n kube-system get deployment/kube-vip-cloud-provider
            ;;
        *) until_true 600 "MetalLB removed" absent wl -n metallb-system get daemonset/metallb-speaker ;;
    esac
    if [ "${distribution}" = k3s ]; then
        replaced() {
            kubectl -n "${ns}" get machines -l cluster.x-k8s.io/control-plane -o json |
                jq -e --arg old " ${servers} " '(.items | length > 0) and all(.items[]; .metadata.name as $name |
                .status.phase == "Running" and (($old | contains(" " + $name + " ")) | not))' > /dev/null
        }
        until_true 1800 "the control planes replaced" replaced
        kubectl -n "${ns}" wait --for=condition=Available "cluster/${name}" --timeout=20m
        on_node() {
            # shellcheck disable=SC2310 # polled with set -e off, so a failed request is only a retry.
            lb_ips || return 1
            node_addresses=$(wl get nodes -o jsonpath='{.items[*].status.addresses[?(@.type=="InternalIP")].address}')
            case " ${node_addresses} " in
                *" ${lb_ip%% *} "*) answers "${lb_ip%% *}" ;;
                *) return 1 ;;
            esac
        }
        until_true 600 "servicelb answers for the Service on a node's address" on_node
    fi
    wl delete namespace e2e-lb --wait --timeout=5m

    change_site_settings

    workers_ready() {
        until_true 1800 "$1 worker nodes ready" sh -c "[ \"\$(KUBECONFIG=${work}/workload kubectl get nodes -l '!node-role.kubernetes.io/control-plane' -o json | jq '[.items[] | select(any(.status.conditions[]; .type == \"Ready\" and .status == \"True\"))] | length')\" = $1 ] && [ \"\$(kubectl -n ${ns} get machines -l cluster.x-k8s.io/deployment-name -o json | jq '.items | length')\" = $1 ]"
    }
    workers() {
        webhook_retried kubectl -n "${ns}" patch "cluster/${name}" --type=json \
            -p "[{\"op\":\"replace\",\"path\":\"/spec/topology/workers/machineDeployments/0/replicas\",\"value\":$1}]"
        workers_ready "$1"
    }
    overcommit_node=$(pve_get nodes | jq -r '[.data[] | select(.status == "online") | .node][0]')
    node_mib=$(pve_get nodes | jq -r --arg n "${overcommit_node}" '.data[] | select(.node == $n) | .maxmem / 1048576 | floor')
    overcommit_vmid=$(pve_get cluster/nextid | jq -r .data)
    pve_post "nodes/${overcommit_node}/qemu" --data-urlencode "vmid=${overcommit_vmid}" --data-urlencode name=e2e-overcommit \
        --data-urlencode "memory=$((node_mib + 1024))"
    overcommit_listed() { pve_get "nodes/${overcommit_node}/qemu/${overcommit_vmid}/status/current" > /dev/null 2>&1; }
    until_true 120 "guest ${overcommit_vmid}" overcommit_listed
    second_worker_placed() {
        # shellcheck disable=SC2310 # polled; a failed read is a no.
        seen=$(kubectl -n "${ns}" get proxmoxmachines -l "cluster.x-k8s.io/cluster-name=${name},cluster.x-k8s.io/deployment-name" -o json |
            jq -c '[.items[] | {name: .metadata.name, node: .status.proxmoxNode, why: [.status.conditions[]? | select(.status != "True") | .message]}]') || return 1
        printf '%s' "${seen}" | jq -e '[.[] | select(.node)] | length == 2' > /dev/null
    }
    placed="a second worker's VM, with a node's memory given out more than once (memoryAdjustment is 0)"

    if [ -n "${creator_config:-}" ]; then
        step "the interface and kubehenge cluster, as a Proxmox VE API token"
        [ -n "${interface_pid}" ] || serve_interface
        listed() { kh_all list -o json | jq -e --arg ns "${ns}" --arg n "${name}" 'any(.[]; .namespace == $ns and .name == $n)' > /dev/null; }
        until_true 120 "the interface listing ${ns}/${name} to the token" listed
        kh kubeconfig "${name}" > "${work}/cli.kubeconfig"
        KUBECONFIG=${work}/cli.kubeconfig kubectl get nodes > /dev/null || fail "the CLI's kubeconfig does not reach the cluster"

        step "scale workers to 2 with kubehenge cluster scale"
        restart_baseline
        kh scale "${name}" --workers md-0=2 > /dev/null
        until_true 600 "${placed}" second_worker_placed
        remove_overcommit
        workers_ready 2
        machine=$(kubectl -n "${ns}" get machines -l cluster.x-k8s.io/deployment-name -o jsonpath='{.items[0].metadata.name}')
        worker_node=$(kubectl -n "${ns}" get machine "${machine}" -o jsonpath='{.status.nodeRef.name}')
        infra=$(kubectl -n "${ns}" get machine "${machine}" -o jsonpath='{.spec.infrastructureRef.name}')
        vmid=$(kubectl -n "${ns}" get proxmoxmachine "${infra}" -o jsonpath='{.spec.virtualMachineID}')
        node=$(kubectl -n "${ns}" get proxmoxmachine "${infra}" -o jsonpath='{.status.proxmoxNode}')

        step "a worker cordoned and uncordoned"
        unschedulable() {
            # shellcheck disable=SC2310 # polled; a failed read is a no.
            cordoned=$(wl get node "${worker_node}" -o jsonpath='{.spec.unschedulable}') || return 1
            [ "${cordoned}" = "$1" ]
        }
        kh machine cordon "${name}" "${machine}"
        until_true 60 "${worker_node} cordoned" unschedulable true
        kh machine uncordon "${name}" "${machine}"
        until_true 60 "${worker_node} uncordoned" unschedulable ''

        step "a worker rebooted"
        described=$(kh get "${name}")
        printf '%s' "${described}" | jq -e --arg m "${machine}" 'any(.machines[]; .name == $m and .reboot)' > /dev/null ||
            fail "the interface offers no reboot of ${machine} to the token"
        vm_uptime() { pve_get "nodes/${node}/qemu/${vmid}/status/current" | jq -r '.data.uptime'; }
        up_before=$(vm_uptime)
        kh machine reboot "${name}" "${machine}"
        rebooted() {
            # shellcheck disable=SC2310 # polled; a failed read is a no.
            up_now=$(vm_uptime) || return 1
            # shellcheck disable=SC2310 # polled; a failed read is a no.
            ready=$(wl get node "${worker_node}" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}') || return 1
            [ "${up_now}" -lt "${up_before}" ] && [ "${ready}" = True ]
        }
        until_true 900 "VM ${vmid} up again from the reboot, and ${worker_node} ready" rebooted
        kubectl -n "${ns}" get machine "${machine}" > /dev/null || fail "the reboot replaced ${machine}"

        step "a worker replaced"
        kh machine replace "${name}" "${machine}" --yes
        until_true 1800 "machine ${machine} replaced" absent kubectl -n "${ns}" get machine "${machine}"
        workers_ready 2

        step "a worker deleted, its pool one smaller"
        machine=$(kubectl -n "${ns}" get machines -l cluster.x-k8s.io/deployment-name -o jsonpath='{.items[0].metadata.name}')
        kh machine delete "${name}" "${machine}" --yes
        until_true 1800 "machine ${machine} deleted" absent kubectl -n "${ns}" get machine "${machine}"
        workers_ready 1
        replicas=$(kubectl -n "${ns}" get "cluster/${name}" -o jsonpath='{.spec.topology.workers.machineDeployments[0].replicas}')
        [ "${replicas}" = 1 ] || fail "the pool asks for ${replicas} workers after the deletion, not 1"
        step "the interface's pages for the cluster, as the token's user reads them"
        token=$(jq -r .token "${KUBEHENGE_LOGIN_FILE}")
        checks_fetch() {
            curl -sS --fail-with-body --cacert "${work}/interface.crt" -H "Authorization: PVEAPIToken=${token}" "https://127.0.0.1:18443$1"
        }
        KUBEHENGE_E2E_APPLIANCE_PAGES=false interface_checks
        . "$(dirname "$0")/command-cluster.sh"
        if [ "${by_command}" = false ]; then
            kill "${interface_pid}" 2> /dev/null || true
            interface_pid=
        fi
    else
        step "scale workers to 2"
        calm_until=$(($(date +%s) + 300))
        # shellcheck disable=SC2310 # a worker that stays busy is said so, and the scale-up goes on.
        until worker_calm; do
            calm_now=$(date +%s)
            if [ "${calm_now}" -ge "${calm_until}" ]; then
                echo "the worker is still busy, scaling up anyway"
                break
            fi
            sleep 10
        done
        vm_cpuunits set
        restart_baseline
        webhook_retried kubectl -n "${ns}" patch "cluster/${name}" --type=json \
            -p '[{"op":"replace","path":"/spec/topology/workers/machineDeployments/0/replicas","value":2}]'
        until_true 600 "${placed}" second_worker_placed
        remove_overcommit
        workers_ready 2
        step "scale workers back to 1"
        workers 1
    fi
    step "nothing restarted while workers came and went"
    upgraded_in_place=
    if [ "${distribution}" = talos ]; then
        until_true 2700 "every node on Talos ${talos_to}" talos_upgraded
        upgraded_in_place=$(kubectl -n "${ns}" get events -o json | jq -r --arg s "${baseline_at}" '[.items[] |
            select((.lastTimestamp // .eventTime // "") >= $s and .reason == "TalosUpgrading") |
            .message | capture("^node (?<node>[^ ]+) installed").node] | unique | join(" ")')
    fi
    restarts_since "while workers were added and removed" "${upgraded_in_place}"
    vm_cpuunits restore

    if [ "${part}" = machines ] && [ "${distribution}" = rke2 ]; then
        step "the only control plane rebooted"
        server=$(kubectl -n "${ns}" get machines -l cluster.x-k8s.io/control-plane -o jsonpath='{.items[0].metadata.name}')
        # shellcheck disable=SC2310 # guest returns each failure itself.
        on_machines "${server}" 'systemctl is-enabled kubehenge-rke2.service && ! test -e /etc/systemd/system/rke2-server.service' ||
            fail "${server} does not start RKE2 through its image's unit alone"
        reboot_machine "${server}"

        step "a worker without the image's unit repaired, then rebooted"
        worker=$(kubectl -n "${ns}" get machines -l cluster.x-k8s.io/deployment-name -o jsonpath='{.items[0].metadata.name}')
        # shellcheck disable=SC2310 # guest returns each failure itself.
        on_machines "${worker}" 'systemctl mask kubehenge-rke2.service' || fail "cannot mask the unit on ${worker}"
        kubectl -n "${ns}" annotate machine "${worker}" kubehenge.dev/rke2-units-
        repaired() {
            # shellcheck disable=SC2310 # polled; a failed read is a no.
            mark=$(kubectl -n "${ns}" get machine "${worker}" -o jsonpath='{.metadata.annotations.kubehenge\.dev/rke2-units}') && [ -n "${mark}" ]
        }
        until_true 900 "${worker}'s RKE2 units repaired" repaired
        # shellcheck disable=SC2310,SC2016 # as above; the VM's shell expands $u.
        on_machines "${worker}" 'u=/etc/systemd/system/rke2-agent.service; test -f $u && ! test -L $u' ||
            fail "the repair left no unit in /etc on ${worker}"
        reboot_machine "${worker}"
    fi

    step "upgrade to ${upgrade}"
    if [ "${distribution}" = talos ]; then
        until_true 2700 "every node on Talos ${talos_to} before the upgrade" talos_upgraded
        talos_last=$(talos_annotation talos-upgraded)
    fi
    old_servers=$(kubectl -n "${ns}" get machines -l cluster.x-k8s.io/control-plane -o jsonpath='{.items[*].metadata.name}')
    old_worker=$(kubectl -n "${ns}" get machines -l cluster.x-k8s.io/deployment-name -o jsonpath='{.items[0].metadata.name}')
    drain_path=/spec/topology/workers/machineDeployments/0/deletion
    webhook_retried kubectl -n "${ns}" patch "cluster/${name}" --type=json \
        -p "[{\"op\":\"add\",\"path\":\"${drain_path}\",\"value\":{\"nodeDrainTimeoutSeconds\":180}}]"
    drain_bounded() {
        seen=$(kubectl -n "${ns}" get machine "$1" -o jsonpath='{.spec.deletion.nodeDrainTimeoutSeconds}') || return 1
        [ "${seen}" = 180 ]
    }
    until_true 120 "${old_worker} given a drain timeout of 180 s" drain_bounded "${old_worker}"
    server_drain_path=/spec/topology/controlPlane/deletion
    webhook_retried kubectl -n "${ns}" patch "cluster/${name}" --type=json \
        -p "[{\"op\":\"add\",\"path\":\"${server_drain_path}\",\"value\":{\"nodeDrainTimeoutSeconds\":180}}]"
    until_true 120 "${old_servers} given a drain timeout of 180 s" drain_bounded "${old_servers}"
    new_namespace wl e2e-drain
    agnhost_deployment e2e-drain held pause
    wl -n e2e-drain patch deployment held -p '{"spec":{"replicas":2,"strategy":{"rollingUpdate":{"maxSurge":0,"maxUnavailable":1}},"template":{"spec":{
        "tolerations":[{"key":"node-role.kubernetes.io/control-plane","operator":"Exists"}],
        "affinity":{"podAntiAffinity":{"requiredDuringSchedulingIgnoredDuringExecution":[{"labelSelector":{"matchLabels":{"app":"held"}},"topologyKey":"kubernetes.io/hostname"}]}}}}}}'
    wl -n e2e-drain rollout status deployment/held --timeout=5m
    wl -n e2e-drain create poddisruptionbudget held --selector=app=held --min-available=2
    if [ "${by_command}" = true ]; then
        wl -n e2e-drain apply -f - << EOF
apiVersion: v1
kind: Service
metadata: {name: e2e-risky}
spec:
  selector: {app: e2e-risky}
  ports: [{port: 443}]
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingWebhookConfiguration
metadata: {name: e2e-risky}
webhooks:
  - name: risky.e2e.kubehenge.dev
    admissionReviewVersions: [v1]
    sideEffects: None
    failurePolicy: Fail
    clientConfig: {service: {namespace: e2e-drain, name: e2e-risky}}
    rules: [{apiGroups: [e2e.kubehenge.dev], apiVersions: [v1], operations: [CREATE], resources: [things]}]
EOF
        # shellcheck disable=SC2310 # the refusal is what is checked.
        if refusal=$(kh upgrade "${name}" --version "${upgrade}" 2>&1 < /dev/null); then
            fail "the upgrade went past its checks without --yes: ${refusal}"
        fi
        case ${refusal} in
            *"may stall: e2e-drain/e2e-risky"*"add --yes"*) ;;
            *) fail "the upgrade was refused for another reason: ${refusal}" ;;
        esac
        asked=$(kubectl -n "${ns}" get "cluster/${name}" -o jsonpath='{.spec.topology.version}')
        [ "${asked}" = "${version}" ] || fail "the refused upgrade left the cluster asking for ${asked}"
        kh accept-upgrade "${name}" --version "${upgrade}"
        accepted=$(annotation "cluster/${name}" kubehenge.dev/acknowledged-upgrade-findings)
        case ${accepted} in
            *e2e-risky*) ;;
            *) fail "the cluster does not say the webhook was accepted: ${accepted}" ;;
        esac
        webhook_retried kh upgrade "${name}" --version "${upgrade}" --yes --no-wait 2> "${work}/upgrade-warnings"
        wl -n e2e-drain delete validatingwebhookconfiguration/e2e-risky service/e2e-risky
    else
        try_on=none
        [ "${distribution}" != kubeadm ] || try_on=server
        upgrade_patch="{\"spec\":{\"topology\":{\"version\":\"${upgrade}\"}}}"
        if [ "${hardening_off}" = true ]; then
            wl -n default create secret generic e2e-hardened --from-literal=key=kept
            upgrade_patch=$(kubectl -n "${ns}" get "cluster/${name}" -o json | jq -c --arg v "${upgrade}" \
                '{spec: {topology: {version: $v, variables: (.spec.topology.variables | map(if .name == "cis" then .value = false else . end))}}}')
        fi
        webhook_retried kubectl -n "${ns}" patch "cluster/${name}" --dry-run="${try_on}" --type=merge -p "${upgrade_patch}" 2> "${work}/upgrade-warnings"
    fi
    cat "${work}/upgrade-warnings" >&2
    [ "${hardening_off}" = false ] || grep -q "CIS hardening off" "${work}/upgrade-warnings" ||
        fail "no warning that CIS hardening is switched off"
    grep -q "Replaces the only control plane" "${work}/upgrade-warnings" ||
        fail "no warning that the upgrade replaces the cluster's only control plane"
    if [ "${distribution}" = kubeadm ] && [ "${by_command}" != true ]; then
        set_window() {
            hour=$(date -u +%H)
            start=$(printf '%02d:00' $(((${hour#0} + $1) % 24)))
            vars=$(kubectl -n "${ns}" get "cluster/${name}" -o json |
                jq -c --arg s "${start}" '[.spec.topology.variables[] | select(.name != "upgrades")] +
                    [{name: "upgrades", value: {mode: "minor", nodeImages: false, window: {start: $s, durationMinutes: 120, timeZone: "Etc/GMT-12"}}}]')
            webhook_retried kubectl -n "${ns}" patch "cluster/${name}" --type=merge -p "{\"spec\":{\"topology\":{\"variables\":${vars}}}}"
        }
        step "no automatic upgrade outside the maintenance window"
        set_window 0
        until_true 600 "the cluster reconciled with its window" sh -c "kubectl -n ${ns} get cluster/${name} -o json | jq -e '.status.observedGeneration == .metadata.generation' >/dev/null"
        until_true 600 "MachinesStalled False, settled" cluster_condition MachinesStalled False Settled
        sleep 60
        kubectl -n "${ns}" get "cluster/${name}" -o json | jq -e --arg v "${version}" \
            '.spec.topology.version == $v and (.metadata.annotations | has("kubehenge.dev/auto-upgraded") | not)' > /dev/null ||
            fail "the cluster was upgraded outside its maintenance window"
        step "the controller upgrades to ${upgrade} by itself once the window opens"
        set_window 12
        upgraded_by_itself() {
            seen=$(kubectl -n "${ns}" get "cluster/${name}" -o json | jq -r '"\(.spec.topology.version), \(.metadata.annotations["kubehenge.dev/auto-upgraded"] // "no automatic upgrade") \([.status.conditions[]? | select(.type == "AutoUpgradeSkipped") | .message] | join(" "))"') || return 1
            case ${seen} in
                "${upgrade}, ${version} to ${upgrade} at "*) ;;
                *) return 1 ;;
            esac
        }
        until_true 600 "an automatic upgrade to ${upgrade}, recorded on the cluster" upgraded_by_itself
        echo "${seen}"
    fi
    roll_stalled() {
        kubectl -n "${ns}" get "cluster/${name}" -o json |
            jq -e --arg r "$1" '.status.conditions // [] | any(.type == "ControlPlaneRollStalled" and .status == "True" and .reason == $r)' > /dev/null
    }
    case ${class} in
        kubehenge-rke2 | kubehenge-k3s)
            # k3s's bootstrap leaves cloud-init in error after a failed first join, though the service retries.
            case ${class} in
                kubehenge-rke2) service=rke2-server expected='done' ;;
                *) service=k3s expected=error ;;
            esac
            joining='' joining_address='' joining_vmid='' joining_node='' state=''
            found_joining() {
                joining=$(kubectl -n "${ns}" get machines -l cluster.x-k8s.io/control-plane -o json |
                    jq -r --arg old " ${old_servers} " '[.items[] | .metadata.name as $n | select($old | contains(" " + $n + " ") | not)][0].spec.infrastructureRef.name // empty')
                [ -n "${joining}" ]
            }
            found_address() {
                joining_address=$(kubectl -n "${ns}" get ipaddresses.ipam.cluster.x-k8s.io -o json |
                    jq -r --arg m "${joining}" '[.items[] | select(.spec.claimRef.name | startswith($m))][0].spec.address // empty')
                [ -n "${joining_address}" ]
            }
            found_vm() {
                joining_vmid=$(kubectl -n "${ns}" get proxmoxmachine "${joining}" -o jsonpath='{.spec.virtualMachineID}')
                joining_node=$(kubectl -n "${ns}" get proxmoxmachine "${joining}" -o jsonpath='{.status.proxmoxNode}')
                [ -n "${joining_vmid}" ] && [ -n "${joining_node}" ]
            }
            cloud_init_ended() {
                # shellcheck disable=SC2310 # polled until cloud-init has ended; a failed attempt is tried again.
                state=$(guest "${joining_node}" "${joining_vmid}" 'cloud-init status 2>&1 || true' 2> /dev/null | sed -n 's/^status: //p') || return 1
                [ -n "${state}" ] && [ "${state}" != running ] && [ "${state}" != 'not started' ]
            }
            until_true 900 "a new control-plane machine" found_joining
            until_true 900 "${joining}'s address" found_address
            on_machines "${old_servers}" "nft add table inet e2e-join && nft add chain inet e2e-join in '{ type filter hook input priority 0; }' && nft add rule inet e2e-join in ip saddr ${joining_address} tcp dport '{ 6443, 9345 }' reject with tcp reset"
            printf 'the old servers refuse %s (%s)\n' "${joining_address}" "${joining}"
            until_true 900 "${joining}'s VM" found_vm
            until_true 1200 "cloud-init finished on ${joining}" cloud_init_ended
            [ "${state}" = "${expected}" ] || fail "cloud-init on ${joining} ended ${state}, not ${expected}, with the cluster's API refusing it"
            # shellcheck disable=SC2310 # guest returns the command's status, which is the one tested.
            guest "${joining_node}" "${joining_vmid}" "journalctl -u ${service}.service --no-pager | grep -q 'Failed to start'" > /dev/null ||
                fail "${service} on ${joining} started although the cluster's API refused it"
            until_true 300 "the roll reported stalled on the Cluster" roll_stalled SuccessorNotReady
            kubectl -n "${ns}" get "cluster/${name}" -o json | jq -r '.status.conditions[] | select(.type == "ControlPlaneRollStalled") | .message'
            on_machines "${old_servers}" 'nft delete table inet e2e-join'
            printf '%s on %s failed to start and cloud-init ended %s; the old servers accept it again\n' "${service}" "${joining}" "${state}"
            ;;
        # A failed kubeadm join is not retried, so kubeadm's upgrade runs without the refused join.
        *) ;;
    esac
    drain_held() {
        # shellcheck disable=SC2310 # a machine still there is the usual answer.
        if absent kubectl -n "${ns}" get machine "$1"; then
            fail "$1 was removed before its drain was seen held"
        fi
        seen=$(kubectl -n "${ns}" get machine "$1" -o json |
            jq -r '.status.conditions[]? | select(.type == "Deleting") | .message') || return 1
        printf '%s' "${seen}" | grep -q 'e2e-drain/held-.*disruption budget'
    }
    until_true 2400 "the drain of control plane ${old_servers} held by the pod disruption budget" drain_held "${old_servers}"
    worker_held=
    servers_removed() {
        # shellcheck disable=SC2310 # polled; a drain not held yet is a no.
        if [ -z "${worker_held}" ] && drain_held "${old_worker}"; then
            worker_held=true
        fi
        absent kubectl -n "${ns}" get machine "${old_servers}"
    }
    until_true 600 "control plane ${old_servers} removed once its drain timeout passed" servers_removed
    [ -n "${worker_held}" ] ||
        until_true 2400 "the drain of ${old_worker} held by the pod disruption budget" drain_held "${old_worker}"
    until_true 600 "${old_worker} removed once its drain timeout passed" absent kubectl -n "${ns}" get machine "${old_worker}"
    kubelet=${upgrade%%+*}
    until_true 3600 "every node on ${kubelet}" sh -c "KUBECONFIG=${work}/workload kubectl get nodes -o json | jq -e --arg v '${kubelet}' '(.items | length == 2) and (.items | all(.status.nodeInfo.kubeletVersion | startswith(\$v))) and (.items | all(any(.status.conditions[]; .type == \"Ready\" and .status == \"True\")))' >/dev/null"
    if [ "${by_command}" = true ]; then
        kh wait "${name}" --for upgraded --timeout 20m
    else
        kubectl -n "${ns}" wait --for=condition=Available "cluster/${name}" --timeout=20m
    fi
    wl get nodes -o wide
    wl delete namespace e2e-drain --wait --timeout=15m
    webhook_retried kubectl -n "${ns}" patch "cluster/${name}" --type=json \
        -p "[{\"op\":\"remove\",\"path\":\"${drain_path}\"},{\"op\":\"remove\",\"path\":\"${server_drain_path}\"}]"
    pool_holds_machines() {
        # shellcheck disable=SC2310 # polled; a failed read is a no.
        machine_vms=$(kubectl -n "${ns}" get proxmoxmachines -l "cluster.x-k8s.io/cluster-name=${name}" -o json |
            jq -c --argjson o "${owner}" '[.items[].spec.virtualMachineID, $o] | sort') || return 1
        # shellcheck disable=SC2310 # polled; a failed read is a no.
        pool_vms=$(pve_get "pools?poolid=${pool_uri}" | jq -c '[.data[0].members[] | select(.type == "qemu") | .vmid] | sort') || return 1
        seen="pool ${pool_vms}, machines and volume owner ${machine_vms}"
        [ "${pool_vms}" = "${machine_vms}" ]
    }
    until_true 300 "pool ${pool} holding the VMs the upgrade made, and no other but the volume owner" pool_holds_machines
    case ${class} in
        kubehenge-rke2 | kubehenge-k3s)
            roll_resumed() {
                # shellcheck disable=SC2310 # the condition's absence is what is waited for.
                ! roll_stalled SuccessorNotReady && kubectl -n "${ns}" get events -o json |
                    jq -e --arg n "${name}" 'any(.items[]; .reason == "ControlPlaneRollResumed" and .involvedObject.name == $n)' > /dev/null
            }
            until_true 300 "the stalled roll cleared, with an event saying so" roll_resumed
            ;;
        *) ;;
    esac
    if [ "${distribution}" = talos ]; then
        talos_image=$(talos_annotation talos-image)
        [ "${talos_image}" = "${talos_to}" ] || fail "the upgrade's machines boot Talos '${talos_image}', not ${talos_to}"
        until_true 600 "every machine on Talos ${talos_to} after the upgrade" machines_on_talos "${talos_to}"
        talos_now=$(talos_annotation talos-upgraded)
        [ "${talos_now}" = "${talos_last}" ] || fail "a machine the upgrade made was upgraded in place: ${talos_now}"
    fi
    if [ "${hardening_off}" = true ]; then
        step "CIS hardening off: what RKE2's profile wrote is gone, and Secrets still read"
        profile_gone() {
            # shellcheck disable=SC2310 # polled; a failed read is a no.
            policies=$(wl get networkpolicies -A -o json) && namespaces=$(wl get namespaces -o json) || return 1
            seen=$(printf '%s%s' "${policies}" "${namespaces}" |
                jq -r '.items[] | select(.metadata.name == "rke2-flannel-host-networking" or (.metadata.annotations // {} | keys | any(startswith("np.rke2.io")))) | "\(.kind) \(.metadata.name)"') || return 1
            [ -z "${seen}" ]
        }
        until_true 900 "no network policy or namespace of RKE2's CIS profile left" profile_gone
        new_namespace wl e2e-dns
        agnhost_pod e2e-dns client pause
        wl -n e2e-dns wait --for=condition=Ready pod/client --timeout=5m
        cluster_dns_answers() {
            # shellcheck disable=SC2310 # polled; a failed query is a no.
            seen=$(wl -n e2e-dns exec client -- dig +short kubernetes.default.svc.cluster.local 2>&1) &&
                printf '%s' "${seen}" | grep -q '^[0-9]'
        }
        until_true 120 "a pod of its own namespace resolving a name through cluster DNS" cluster_dns_answers
        wl delete namespace e2e-dns --wait=false
        for account_ns in kube-system kube-public default kube-node-lease; do
            mounts=$(wl -n "${account_ns}" get serviceaccount default -o jsonpath='{.automountServiceAccountToken}')
            [ "${mounts}" != false ] || fail "the default ServiceAccount of ${account_ns} still mounts no token"
        done
        kept=$(wl -n default get secret e2e-hardened -o jsonpath='{.data.key}' | base64 -d)
        [ "${kept}" = kept ] || fail "a Secret stored under CIS hardening reads '${kept}'"
    fi
    check_sign_in
    if [ -n "${gateway_api_chart}" ]; then
        # shellcheck disable=SC2310 # until_true exits its subshell on a timeout, so the Job is dumped first.
        (until_true 300 "${gateway_api_chart} holds the Gateway API after the upgrade" gateway_api_chart_holds) || {
            gateway_api_chart_job >&2
            exit 1
        }
    fi
    until_true 300 "the Gateway API's objects after the upgrade, each held once" gateway_api_held
    until_true 300 "Traefik's Gateway is programmed after the upgrade" gateway_programmed
fi

if [ "${distribution}" != talos ]; then
    step "every node's chrony uses the hypervisor's clock as a source"
    # chrony prefers a configured server of a lower stratum, so the host's clock need only be usable
    # (no '?' in the second column). An 'x' less than a second off is a host whose own clock drifts.
    # shellcheck disable=SC2016 # the node's shell expands it.
    clock_check='sources=$(chronyc -n sources) && printf "%s\n" "${sources}" | grep -Eq "^#([*+-] KVM |x KVM .* [-+]?[0-9]+(ns|us|ms)\[)" &&
        printf "%s\n" "${sources}" | grep -q "^.[*] " || { printf "%s\n" "${sources}"; exit 1; }'
    chrony_uses_host_clock() { seen=$(on_machines "$1" "${clock_check}"); }
    for m in $(kubectl -n "${ns}" get machines -l "cluster.x-k8s.io/cluster-name=${name}" -o jsonpath='{.items[*].metadata.name}'); do
        until_true 120 "chrony on ${m} synced, with the hypervisor's clock usable" chrony_uses_host_clock "${m}"
    done

    step "every node runs ${node_os} with SELinux enforcing, and nothing it ran was denied"
    case ${node_os} in
        almalinux-*) os_id=almalinux ;;
        rocky-*) os_id=rocky ;;
        leap-*) os_id=opensuse-leap ;;
        *) fail "no operating system ID known for ${node_os}" ;;
    esac
    selinux_check="
        . /etc/os-release
        case \"\${ID} \${VERSION_ID}\" in
            '${os_id} ${node_release}' | '${os_id} ${node_release}'.*) ;;
            *) echo \"runs \${ID} \${VERSION_ID}\"; exit 1 ;;
        esac
        [ \"\$(getenforce)\" = Enforcing ] || { echo \"SELinux is \$(getenforce)\"; exit 1; }
        if touch /usr/.kubehenge-e2e 2> /dev/null; then rm -f /usr/.kubehenge-e2e; echo '/usr is writable'; exit 1; fi
        denials=\$({ journalctl -k -b --no-pager -q; cat /var/log/audit/audit.log 2>/dev/null; } | grep 'avc: *denied' || true)
        [ -z \"\${denials}\" ] || { printf '%s\n' \"\${denials}\" | tail -n 20; exit 1; }"
    for m in $(kubectl -n "${ns}" get machines -o jsonpath='{.items[*].metadata.name}'); do
        # shellcheck disable=SC2310 # its output says why, which the failure reports.
        if ! out=$(on_machines "${m}" "${selinux_check}"); then
            printf '%s\n' "${out}" >&2
            fail "${m} does not enforce SELinux on ${node_os}, or something it ran was denied"
        fi
    done
    if [ "${fips}" = true ]; then
        step "every node runs in FIPS mode, and RKE2's binaries are its BoringCrypto builds"
        fips_check="
            grep -qw fips=1 /proc/cmdline || { echo 'the kernel command line has no fips=1'; exit 1; }
            [ \"\$(cat /proc/sys/crypto/fips_enabled)\" = 1 ] || { echo \"fips_enabled is \$(cat /proc/sys/crypto/fips_enabled)\"; exit 1; }
            [ \"\$(update-crypto-policies --show)\" = FIPS ] || { echo \"the crypto policy is \$(update-crypto-policies --show)\"; exit 1; }
            test -e /usr/lib64/ossl-modules/fips.so || { echo 'OpenSSL has no fips.so'; exit 1; }
            rke2=\$(find /usr/local/bin /opt/rke2 /var/lib/rancher/rke2 -name rke2 -type f 2>/dev/null | head -n 1)
            [ -n \"\${rke2}\" ] || { echo 'no rke2 binary'; exit 1; }
            \"\${rke2}\" --version | grep -q 'X:boringcrypto' || { echo \"rke2 reports: \$(\"\${rke2}\" --version | tail -n 1)\"; exit 1; }
            for b in kubelet containerd; do
                f=\$(find /var/lib/rancher/rke2 -name \"\${b}\" -type f 2>/dev/null | head -n 1)
                [ -n \"\${f}\" ] || { echo \"no \${b} binary\"; exit 1; }
                grep -qa 'X:boringcrypto' \"\${f}\" || { echo \"\${f} is not a BoringCrypto build\"; exit 1; }
            done
            echo \"fips=1, fips_enabled 1, policy FIPS, fips.so; \$(\"\${rke2}\" --version | tail -n 1)\""
        for m in $(kubectl -n "${ns}" get machines -o jsonpath='{.items[*].metadata.name}'); do
            # shellcheck disable=SC2310 # its output says why, which the failure reports.
            if ! out=$(on_machines "${m}" "${fips_check}"); then
                printf '%s\n' "${out}" >&2
                fail "${m} does not run in FIPS mode with RKE2's BoringCrypto binaries"
            fi
            echo "${m}: ${out}"
        done
    fi
fi

if [ "${replaces_machines}" = true ]; then
    step "a paused worker VM is reported, and the report cleared once it runs"
    worker=$(kubectl -n "${ns}" get machines -l "cluster.x-k8s.io/cluster-name=${name},!cluster.x-k8s.io/control-plane" -o jsonpath='{.items[0].metadata.name}')
    [ -n "${worker}" ] || fail "no worker machine to pause"
    infra=$(kubectl -n "${ns}" get machine "${worker}" -o jsonpath='{.spec.infrastructureRef.name}')
    vmid=$(kubectl -n "${ns}" get proxmoxmachine "${infra}" -o jsonpath='{.spec.virtualMachineID}')
    node=$(kubectl -n "${ns}" get proxmoxmachine "${infra}" -o jsonpath='{.status.proxmoxNode}')
    webhook_retried kubectl -n "${ns}" annotate "machine/${worker}" cluster.x-k8s.io/skip-remediation= > /dev/null
    pve_post "nodes/${node}/qemu/${vmid}/status/suspend"
    vms_paused() {
        kubectl -n "${ns}" get "cluster/${name}" -o json | jq -e --arg m "${worker} (VM ${vmid} on ${node}) paused" \
            '.status.conditions // [] | any(.type == "VMsNotRunning" and .status == "True" and .reason == "Paused" and (.message | startswith($m)))' > /dev/null &&
            kubectl -n "${ns}" get events -o json | jq -e --arg n "${name}" 'any(.items[]; .reason == "VMsNotRunning" and .involvedObject.name == $n)' > /dev/null
    }
    until_true 600 "the Cluster saying VM ${vmid} of ${worker} is paused, with an event" vms_paused
    pve_post "nodes/${node}/qemu/${vmid}/status/resume"
    vms_running() {
        kubectl -n "${ns}" get "cluster/${name}" -o json | jq -e '.status.conditions // [] | all(.type != "VMsNotRunning")' > /dev/null &&
            kubectl -n "${ns}" get events -o json | jq -e --arg n "${name}" 'any(.items[]; .reason == "VMsRunning" and .involvedObject.name == $n)' > /dev/null
    }
    until_true 300 "the report cleared, with an event saying so" vms_running
    webhook_retried kubectl -n "${ns}" annotate "machine/${worker}" cluster.x-k8s.io/skip-remediation- > /dev/null
    until_true 600 "worker ${worker} ready again" sh -c "kubectl -n ${ns} get machine ${worker} -o json | jq -e '.status.conditions // [] | any(.type == \"Ready\" and .status == \"True\")' >/dev/null"

    step "a worker VM renamed in Proxmox VE gets its name back"
    vm_name() { pve_get "nodes/${node}/qemu/${vmid}/config" | jq -r '.data.name'; }
    own_name=$(vm_name)
    pve -X PUT -d name=e2e-renamed "${KUBEHENGE_PROXMOX_URL}/api2/json/nodes/${node}/qemu/${vmid}/config" > /dev/null
    renamed_back() {
        # shellcheck disable=SC2310 # polled; a failed read is a no.
        seen=$(vm_name) || return 1
        [ "${seen}" = "${own_name}" ] && kubectl -n "${ns}" get events -o json | jq -e --arg n "${name}" --arg v "VM ${vmid} " \
            'any(.items[]; .reason == "VMRenamedBack" and .involvedObject.name == $n and (.message | startswith($v)))' > /dev/null
    }
    until_true 90 "VM ${vmid} named ${own_name} again, with a VMRenamedBack event" renamed_back
    kubectl -n "${ns}" get machine "${worker}" > /dev/null || fail "the rename replaced ${worker}"

    case ${class} in
        kubehenge-rke2 | kubehenge-k3s)
            step "a worker whose certificates run out within 60 days is replaced"
            worker=$(kubectl -n "${ns}" get machines -l "cluster.x-k8s.io/cluster-name=${name},!cluster.x-k8s.io/control-plane" -o jsonpath='{.items[0].metadata.name}')
            worker_node=$(kubectl -n "${ns}" get machine "${worker}" -o jsonpath='{.status.nodeRef.name}')
            [ -n "${worker_node}" ] || fail "no worker node to report certificates of"
            reported=$(date -u +%Y-%m-%dT%H:%M:%SZ)
            expires=$(date -u -d '+45 days' +%Y-%m-%dT%H:%M:%SZ)
            wl create -f - << EOF
apiVersion: v1
kind: Event
metadata: {generateName: e2e-certificates-, namespace: default}
involvedObject: {kind: Node, name: ${worker_node}, uid: ${worker_node}}
type: Warning
reason: CertificateExpirationWarning
message: "Node certificates require attention - restart ${distribution} on this node to trigger automatic rotation: agent/client-kubelet.crt: certificate system:node:${worker_node} will expire within 120 days at ${expires}"
source: {component: e2e}
firstTimestamp: ${reported}
lastTimestamp: ${reported}
count: 1
EOF
            certificates_condition() {
                kubectl -n "${ns}" get "cluster/${name}" -o json |
                    jq -e --arg r "$1" '.status.conditions // [] | any(.type == "CertificatesExpiring" and .status == "True" and .reason == $r)' > /dev/null
            }
            until_true 600 "the Cluster says the worker's certificates are being renewed" certificates_condition Renewing
            kubectl -n "${ns}" get events -o json |
                jq -e --arg w "${worker}" 'any(.items[]; .reason == "RenewingCertificates" and (.message | contains($w)))' > /dev/null ||
                fail "no RenewingCertificates event names ${worker}"
            until_true 1800 "machine ${worker} replaced" absent kubectl -n "${ns}" get machine "${worker}"
            workers 1
            certificates_renewed() {
                # shellcheck disable=SC2310 # the condition's absence is what is waited for.
                ! certificates_condition Renewing && kubectl -n "${ns}" get events -o json |
                    jq -e --arg n "${name}" 'any(.items[]; .reason == "CertificatesRenewed" and .involvedObject.name == $n)' > /dev/null
            }
            until_true 600 "the condition cleared, with an event saying so" certificates_renewed
            ;;
        *) ;;
    esac

    step "a dead worker is replaced"
    grace_vars=$(kubectl -n "${ns}" get "cluster/${name}" -o json |
        jq -c '[.spec.topology.variables // [] | .[] | select(.name != "hostOutageGraceMinutes")] + [{name: "hostOutageGraceMinutes", value: 5}]')
    webhook_retried kubectl -n "${ns}" patch "cluster/${name}" --type=json -p '[{"op": "add", "path": "/spec/topology/variables", "value": '"${grace_vars}"'}, {"op": "add", "path": "/spec/topology/workers/machineDeployments/0/healthCheck", "value": {
  "checks": {"nodeStartupTimeoutSeconds": 1200, "unhealthyNodeConditions": [
    {"type": "Ready", "status": "Unknown", "timeoutSeconds": 60}, {"type": "Ready", "status": "False", "timeoutSeconds": 300}]},
  "remediation": {"maxInFlight": 1}}}]'
    until_true 120 "the workers' health check at 60 s for Unknown and 300 s for False" sh -c "kubectl -n ${ns} get machinehealthchecks -o json |
    jq -e '[.items[] | select(.spec.selector.matchLabels[\"topology.cluster.x-k8s.io/deployment-name\"] == \"md-0\")
    | .spec.checks.unhealthyNodeConditions | map({(.status): .timeoutSeconds}) | add] | length > 0 and all(. == {\"Unknown\": 60, \"False\": 300})' >/dev/null"
    machine=$(kubectl -n "${ns}" get machines -l cluster.x-k8s.io/deployment-name -o json | jq -r '[.items[] | select(.metadata.deletionTimestamp == null)][0].metadata.name // empty')
    [ -n "${machine}" ] || fail "no worker machine to stop"
    infra=$(kubectl -n "${ns}" get machine "${machine}" -o jsonpath='{.spec.infrastructureRef.name}')
    vmid=$(kubectl -n "${ns}" get proxmoxmachine "${infra}" -o jsonpath='{.spec.virtualMachineID}')
    node=$(kubectl -n "${ns}" get proxmoxmachine "${infra}" -o jsonpath='{.status.proxmoxNode}')
    persistent_volume
    # Proxmox VE refuses to remove a drive from a protected VM, so the flag goes on after the volume.
    vm_protection 1
    if [ -n "${KUBEHENGE_E2E_NTP_BLOCK:-}" ]; then
        : "${KUBEHENGE_E2E_NTP_UNBLOCK:?}"
        sh -c "${KUBEHENGE_E2E_NTP_BLOCK}"
        ntp_blocked=1
    fi
    printf 'stopping VM %s (%s) on %s\n' "${vmid}" "${machine}" "${node}"
    pve --retry 3 --retry-delay 2 -X POST "${KUBEHENGE_PROXMOX_URL}/api2/json/nodes/${node}/qemu/${vmid}/status/stop" > /dev/null
    vm_stopped_held() {
        kubectl -n "${ns}" get "cluster/${name}" -o json |
            jq -e '.status.conditions // [] | any(.type == "RemediationHeld" and .status == "True" and .reason == "VMStopped")' > /dev/null
    }
    until_true 300 "the Cluster holds the stopped VM's replacement" vm_stopped_held
    says_protected() {
        # shellcheck disable=SC2310 # polled; a failed read is a no.
        seen=$(kubectl -n "${ns}" get proxmoxmachine "${infra}" -o json |
            jq -c '[.status.conditions[]? | select(.type == "VirtualMachineProvisioned") | {reason, message}]') || return 1
        printf '%s' "${seen}" | jq -e --arg c "qm set ${vmid} --protection 0" 'any(.[]; .reason == "DeletionFailed" and (.message | contains("protection flag") and contains($c)))' > /dev/null
    }
    until_true 1200 "ProxmoxMachine ${infra} saying VM ${vmid} is not deleted for its protection flag" says_protected
    # shellcheck disable=SC2310 # its failure is the message.
    pve_get "nodes/${node}/qemu/${vmid}/status/current" > /dev/null || fail "protected VM ${vmid} was destroyed"
    vm_protection 0
    until_true 600 "machine ${machine} removed once the protection flag is cleared" absent kubectl -n "${ns}" get machine "${machine}"
    workers 1

    if [ -n "${ntp_blocked:-}" ]; then
        step "the replacement joined with no time server answering, its clock set from the hypervisor's"
        replacement=$(kubectl -n "${ns}" get machines -l cluster.x-k8s.io/deployment-name -o jsonpath='{.items[0].metadata.name}')
        # shellcheck disable=SC2016 # the node's shell expands it.
        unanswered_check='sources=$(chronyc -n sources) && printf "%s\n" "${sources}" |
            awk "/^\^/ { servers++; if (\$5 != 0) answered++ } /^#[*] KVM / { host = 1 } END { exit !(servers && !answered && host) }" ||
            { printf "%s\n" "${sources}"; exit 1; }'
        clock_from_host() { seen=$(on_machines "${replacement}" "${unanswered_check}"); }
        until_true 60 "${replacement} on the hypervisor's clock, with every time server unanswered" clock_from_host
        sh -c "${KUBEHENGE_E2E_NTP_UNBLOCK}"
        ntp_blocked=
    fi

    step "a worker the management cluster forgot keeps its address"
    worker=$(kubectl -n "${ns}" get machines -l "cluster.x-k8s.io/cluster-name=${name},!cluster.x-k8s.io/control-plane" -o json | jq -r '[.items[] | select(.metadata.deletionTimestamp == null)][0].metadata.name // empty')
    [ -n "${worker}" ] || fail "no worker machine to forget"
    infra=$(kubectl -n "${ns}" get machine "${worker}" -o jsonpath='{.spec.infrastructureRef.name}')
    vmid=$(kubectl -n "${ns}" get proxmoxmachine "${infra}" -o jsonpath='{.spec.virtualMachineID}')
    node=$(kubectl -n "${ns}" get proxmoxmachine "${infra}" -o jsonpath='{.status.proxmoxNode}')
    kept_claim=$(kubectl -n "${ns}" get ipaddressclaims.ipam.cluster.x-k8s.io -l "cluster.x-k8s.io/cluster-name=${name}" -o json |
        jq -r --arg i "${infra}" '[.items[] | select(.metadata.name | startswith($i) | not)][0].metadata.name // empty')
    [ -n "${kept_claim}" ] || fail "no other claim of ${name} to ask an address for"
    address_json=$(kubectl -n "${ns}" get ipaddresses.ipam.cluster.x-k8s.io -o json |
        jq -c --arg i "${infra}" '[.items[] | select(.spec.claimRef.name | startswith($i))][0] // empty')
    [ -n "${address_json}" ] || fail "no address of ${infra}"
    forgotten=$(printf '%s' "${address_json}" | jq -r '.spec.address')
    printf 'forgetting %s (VM %s on %s, %s)\n' "${worker}" "${vmid}" "${node}" "${forgotten}"
    webhook_retried kubectl -n "${ns}" patch "cluster/${name}" --type merge -p '{"spec":{"paused":true}}'
    for object in "ipaddresses.ipam.cluster.x-k8s.io/$(printf '%s' "${address_json}" | jq -r '.metadata.name')" \
        "ipaddressclaims.ipam.cluster.x-k8s.io/$(printf '%s' "${address_json}" | jq -r '.spec.claimRef.name')" \
        "proxmoxmachine/${infra}" "machine/${worker}"; do
        webhook_retried kubectl -n "${ns}" patch "${object}" --type merge -p '{"metadata":{"finalizers":null}}' > /dev/null
        webhook_retried kubectl -n "${ns}" delete "${object}" --wait=false --ignore-not-found > /dev/null
    done
    webhook_retried kubectl -n "${ns}" patch "cluster/${name}" --type merge -p '{"spec":{"paused":false}}'
    forged=$(printf '%s' "${address_json}" | jq -c --arg c "${kept_claim}" '{apiVersion, kind, metadata: {name: "e2e-forgotten", namespace: .metadata.namespace},
        spec: (.spec | .claimRef.name = $c)}')
    printf '%s' "${forged}" > "${work}/forged.json"
    set +e
    refusal=$(webhook_retried kubectl create -f "${work}/forged.json" 2>&1)
    refused=$?
    set -e
    [ "${refused}" -ne 0 ] || fail "an address a VM the management cluster forgot has was handed out"
    case "${refusal}" in
        *"VM ${vmid}"*) ;;
        *) fail "the refusal does not name VM ${vmid}: ${refusal}" ;;
    esac
    held() { kubectl -n "${ns}" get ipaddresses.ipam.cluster.x-k8s.io -l "kubehenge.dev/held-for-vm=${vmid}" -o json | jq -e --arg a "${forgotten}" 'any(.items[]; .spec.address == $a)' > /dev/null; }
    until_true 60 "the address held for VM ${vmid}" held
    replacement_address() {
        new_worker=$(kubectl -n "${ns}" get machines -l "cluster.x-k8s.io/cluster-name=${name},!cluster.x-k8s.io/control-plane" -o json | jq -r '[.items[] | select(.metadata.deletionTimestamp == null)][0].metadata.name // empty')
        [ -n "${new_worker}" ] || return 1
        new_infra=$(kubectl -n "${ns}" get machine "${new_worker}" -o jsonpath='{.spec.infrastructureRef.name}')
        new_address=$(kubectl -n "${ns}" get ipaddresses.ipam.cluster.x-k8s.io -o json |
            jq -r --arg i "${new_infra}" '[.items[] | select(.spec.claimRef.name | startswith($i))][0].spec.address // empty')
        [ -n "${new_address}" ]
    }
    until_true 600 "the replacement worker has an address" replacement_address
    [ "${new_address}" != "${forgotten}" ] || fail "the replacement worker has the forgotten VM's address, ${forgotten}"
    pve --retry 3 --retry-delay 2 -X POST "${KUBEHENGE_PROXMOX_URL}/api2/json/nodes/${node}/qemu/${vmid}/status/stop" > /dev/null
    until_true 120 "VM ${vmid} stopped" sh -c "curl -sS --fail ${curl_ca} -H 'Authorization: PVEAPIToken=${KUBEHENGE_PROXMOX_TOKEN}' '${KUBEHENGE_PROXMOX_URL}/api2/json/nodes/${node}/qemu/${vmid}/status/current' | jq -e '.data.status == \"stopped\"' > /dev/null"
    pve_delete "nodes/${node}/qemu/${vmid}?purge=1&destroy-unreferenced-disks=1"
    wl delete node "${worker}" --ignore-not-found > /dev/null
    until_true 120 "the hold on ${forgotten} gone" sh -c "held=\$(kubectl -n ${ns} get ipaddresses.ipam.cluster.x-k8s.io -l kubehenge.dev/held-for-vm=${vmid} -o name) && [ -z \"\$held\" ]"
fi

if [ "${replaces_machines}" = false ] && [ "${behind_proxy}" = true ]; then
    change_site_settings
fi

step "the logs and events of both clusters hold nothing a healthy run does not"
scan_get_management() { kubectl get --raw "$1"; }
scan_get_workload() { wl get --raw "$1"; }
scan_cluster management scan_get_management
scan_cluster workload scan_get_workload
scan_text interface "${work}/interface.log"
scan_report "$(basename "$0" .sh)"

step "delete, held up by a worker, reported stalled and abandoned"
hold=e2e.kubehenge.dev/hold
worker=$(kubectl -n "${ns}" get machines -l "cluster.x-k8s.io/cluster-name=${name},!cluster.x-k8s.io/control-plane" -o json | jq -r '[.items[] | select(.metadata.deletionTimestamp == null)][0].metadata.name // empty')
[ -n "${worker}" ] || fail "no worker machine to hold the deletion up with"
webhook_retried kubectl -n "${ns}" patch "machine/${worker}" --type json -p "[{\"op\":\"add\",\"path\":\"/metadata/finalizers/-\",\"value\":\"${hold}\"}]" > /dev/null
set +e
refusal=$(webhook_retried creator -n "${ns}" delete "cluster/${name}" --wait=false 2>&1)
deleted=$?
set -e
[ "${deleted}" -ne 0 ] || fail "the cluster was deleted without kubehenge.dev/allow-deletion"
case "${refusal}" in
    *kubehenge.dev/allow-deletion*) ;;
    *) fail "the unannotated delete failed for another reason: ${refusal}" ;;
esac
if [ "${by_command}" = true ]; then
    webhook_retried kh delete "${name}" --yes --no-wait
else
    webhook_retried creator -n "${ns}" annotate "cluster/${name}" kubehenge.dev/allow-deletion=true > /dev/null
    webhook_retried creator -n "${ns}" delete "cluster/${name}" --wait=false
fi
deletion_holds() {
    kubectl -n "${ns}" get "cluster/${name}" -o json | jq -e --arg m "${worker}" --arg h "${hold}" \
        '.metadata.annotations["kubehenge.dev/deletion-status"] // "{}" | fromjson | .waiting // [] | any(.kind == "Machine" and .name == $m and ((.finalizers // []) | index($h)))' > /dev/null
}
until_true 600 "the deletion's status naming ${worker}" deletion_holds
deletion_stalled() {
    kubectl -n "${ns}" get "cluster/${name}" -o json | jq -e '.status.conditions // [] | any(.type == "DeletionStalled" and .status == "True")' > /dev/null &&
        kubectl -n "${ns}" get events -o json | jq -e --arg n "${name}" 'any(.items[]; .reason == "DeletionStalled" and .involvedObject.name == $n)' > /dev/null
}
until_true 600 "the deletion reported stalled, with an event" deletion_stalled
kubectl -n "${ns}" get "cluster/${name}" -o json | jq -r '.status.conditions[] | select(.type == "DeletionStalled") | .message'
# shellcheck disable=SC2310 # the refusal is what is checked, and webhook_retried needs no set -e.
if webhook_retried kubectl -n "${ns}" annotate "cluster/${name}" "kubehenge.dev/abandon-deletion=not-${name}" > /dev/null 2>&1; then
    fail "the abandonment was taken with another cluster's name"
fi
webhook_retried kubectl -n "${ns}" annotate "cluster/${name}" "kubehenge.dev/abandon-deletion=${name}" > /dev/null
if [ "${by_command}" = true ]; then
    kh wait "${name}" --for deleted --timeout 15m
    # shellcheck disable=SC2310 # absent's answer is what is checked.
    absent kubectl -n "${ns}" get cluster "${name}" || fail "kubehenge cluster wait said ${name} is gone, and it is there"
else
    kubectl -n "${ns}" wait --for=delete "cluster/${name}" --timeout=15m
fi
abandoned=$(kubectl -n "${ns}" get events -o json)
printf '%s' "${abandoned}" | jq -e --arg n "${name}" 'any(.items[]; .reason == "AbandoningDeletion" and .involvedObject.name == $n)' > /dev/null ||
    fail "no AbandoningDeletion event"
left=$(printf '%s' "${abandoned}" | jq -r --arg n "${name}" '.items[] | select(.reason == "LeftBehind" and .involvedObject.name == $n) | .note // .message')
[ -z "${left}" ] || fail "the abandoned deletion left behind: ${left}"
# shellcheck disable=SC2310 # polled; a failed request leaves the pool counted as there.
pool_removed() { pools=$(pve_get pools) && ! printf '%s' "${pools}" | jq -e --arg p "${pool}" '.data[] | select(.poolid == $p)' > /dev/null; }
until_true 300 "pool ${pool} removed" pool_removed
users=$(pve_get access/users)
printf '%s' "${users}" | jq -e --arg u "${user}" '[.data[] | select(.userid == $u)] | length == 0' > /dev/null || fail "user ${user} is still there"
vms=$(pve_get "cluster/resources?type=vm")
printf '%s' "${vms}" | jq -e --argjson o "${owner}" --arg n "${name}" '[.data[] | select(.vmid == $o or (.name // "" | startswith($n + "-")))] | length == 0' > /dev/null ||
    fail "VMs of the cluster are still there"
if [ -n "${KUBEHENGE_E2E_NAMESPACE:-}" ]; then
    keys=secret/${name}-backup-keys
    left_of_cluster() {
        objects=$(kubectl -n "${ns}" get secrets,configmaps,machines -l "cluster.x-k8s.io/cluster-name=${name}" -o name) || return 1
        printf '%s\n' "${objects}" | grep -vxF -e "${keys}" -e '' || true
    }
    # shellcheck disable=SC2310 # polled; a failed request counts as something left.
    nothing_left() { left=$(left_of_cluster) && [ -z "${left}" ]; }
    # shellcheck disable=SC2310 # until_true fails on its own; the subshell lets the leftovers be named.
    if ! (until_true 300 "nothing of ${name} left in ${ns}" nothing_left); then
        left=$(left_of_cluster) || left='(no answer)'
        fail "still in ${ns}: ${left}"
    fi
    if [ "${restores_etcd}" = true ]; then
        kubectl -n "${ns}" get "${keys}" > /dev/null || fail "${name}'s backup keys went with it"
    fi
    kubectl -n "${ns}" delete "${keys}" --ignore-not-found > /dev/null
elif ! kubectl delete namespace "${ns}" --wait --timeout=5m; then
    left=$(kubectl get namespace "${ns}" -o jsonpath='{range .status.conditions[?(@.status=="True")]}{.message}; {end}' || true)
    fail "namespace ${ns} is still there: ${left}"
fi
if [ -n "${KUBEHENGE_E2E_NAMESPACE:-}" ]; then
    secrets_gone() {
        secrets=$(kubectl -n "${ns}" get secrets -o json) || return 1
        seen=$(printf '%s' "${secrets}" | jq -r --arg n "${name}" '[.items[] | select(.metadata.name | startswith($n + "-")) | .metadata.name + " (owners: " + ([.metadata.ownerReferences[]?.kind] | join(",")) + ")"] | join(", ")')
        [ -z "${seen}" ]
    }
    until_true 300 "the cluster's Secrets in ${ns} removed" secrets_gone
fi

clusters=$(kubectl get clusters --all-namespaces -o json)
if printf '%s' "${clusters}" | jq -e --arg c "${class}" '[.items[] | select(.spec.topology.classRef.name == $c)] | length == 0' > /dev/null; then
    step "${class}'s providers stop with its last cluster"
    until_true 300 "${class}'s providers idle" providers_idle "${class}"
fi

printf '\nPASS\n'

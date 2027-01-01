#!/bin/sh
set -eu

dir=${1:?usage: $0 <directory> [command...]}
shift
# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"

check_mtu() {
    new_namespace kubectl e2e-mtu
    netpol_probe e2e-mtu probe
    mtu=$(kubectl -n e2e-mtu exec probe -- cat /sys/class/net/eth0/mtu)
    [ "${mtu}" = "$((TF_VAR_mtu - 50))" ] || fail "a pod's MTU is ${mtu}, not $((TF_VAR_mtu - 50)) for VMs on ${TF_VAR_mtu}"
    pve=$(kubectl -n kubehenge-system get deployment/kubehenge-controller -o json |
        jq -r '.spec.template.spec.containers[0].env[] | select(.name == "KUBEHENGE_PROXMOX_URL") | .value')
    pve=${pve#*://}
    # shellcheck disable=SC2016 # expanded by the pod's shell
    kubectl -n e2e-mtu exec -i probe -- sh -c 'cat > /tmp/ca.crt
        [ -s /tmp/ca.crt ] || cp /etc/ssl/certs/ca-certificates.crt /tmp/ca.crt
        size=$(curl -sS --fail --max-time 60 --cacert /tmp/ca.crt -o /dev/null -w "%{size_download}" "$1") && [ "${size}" -gt 1000000 ]' \
        sh "https://${pve%%/*}/pve2/js/pvemanagerlib.js" < "${KUBEHENGE_PROXMOX_CA:-/dev/null}" ||
        fail "a pod cannot download megabytes from Proxmox VE with VMs on MTU ${TF_VAR_mtu}"
    kubectl delete namespace e2e-mtu --wait=false
}

check_dual_stack() {
    dual_nodes() {
        kubectl get nodes -o json | jq -e '.items | length > 0 and all(.[];
            [.status.addresses[] | select(.type == "InternalIP") | .address | contains(":")] == [false, true])' > /dev/null
    }
    until_true 300 "every node has an InternalIP of each family, IPv4 first" dual_nodes
    new_namespace kubectl e2e-dual
    netpol_probe e2e-dual web app=web netexec
    netpol_probe e2e-dual client
    kubectl -n e2e-dual apply -f - << 'EOF'
apiVersion: v1
kind: Service
metadata:
  name: web
spec:
  ipFamilyPolicy: RequireDualStack
  selector:
    app: web
  ports:
    - port: 8080
EOF
    ips=$(kubectl -n e2e-dual get pod/web service/web -o json |
        jq -r '[.items[] | [.status.podIPs // empty | .[].ip] + (.spec.clusterIPs // [])] | add | .[]')
    families=
    for ip in ${ips}; do
        case ${ip} in
            *:*) families="${families}6" target="[${ip}]:8080" ;;
            *) families="${families}4" target="${ip}:8080" ;;
        esac
        until_true 120 "a pod reaches ${ip}" netpol_reaches e2e-dual/client "${target}"
    done
    [ "${families}" = 4646 ] || fail "the pod and the Service do not each hold IPv4 and then IPv6: ${ips}"
    # shellcheck disable=SC2016 # expanded by the pod's shell
    kubectl -n e2e-dual exec client -- sh -c 'sa=/var/run/secrets/kubernetes.io/serviceaccount
        curl -sS --fail --max-time 30 --cacert "${sa}/ca.crt" -H "Authorization: Bearer $(cat "${sa}/token")" \
            https://kubernetes.default.svc/readyz > /dev/null' || fail "a pod cannot call the Kubernetes API"
    until_true 120 "a pod reaches Proxmox VE's API over IPv6" \
        netpol_reaches e2e-dual/client "[${KUBEHENGE_E2E_IPV6_GATEWAY:?}]:8006"
    kubectl delete namespace e2e-dual --wait --timeout=5m
}

if [ "${TF_VAR_ipv6:-}" = true ]; then
    # shellcheck disable=SC2089 # JSON for OpenTofu, not shell words
    export TF_VAR_version_overrides="{\"kubernetes\":\"${behind_kubernetes}\"}"
fi

step apply
apply_management_cluster

step nodes
check_nodes

step providers
check_providers

step "cluster topology and TLS verification"
check_topology_and_tls

step "Kubehenge's controller and ClusterClasses"
check_kubehenge

step "the backup volume is bound, its store ready and the nodes labelled with their zones"
check_backup_volume

step "NetworkPolicies hold Kubehenge's pods"
check_network_policies

if [ -n "${TF_VAR_mtu:-}" ]; then
    step "pods on VMs with MTU ${TF_VAR_mtu}"
    check_mtu
fi

step "no pod falls short of Pod Security's restricted level"
check_management_restricted_pods

step "capmox signs in to Proxmox VE with least privilege"
check_capmox_privileges

step "the weekly template build signs in to Proxmox VE with least privilege"
check_template_builder_privileges

if [ "${TF_VAR_ipv6:-}" = true ]; then
    step "dual stack: nodes, pods and Services hold both families"
    check_dual_stack

    step "the dual-stack cluster upgrades Kubernetes"
    # shellcheck disable=SC2090 # JSON for OpenTofu, not shell words
    export TF_VAR_version_overrides='{}'
    apply_management_cluster
    kubernetes=$(tested_version kubernetes)
    upgraded() {
        kubectl get nodes -o json | jq -e --arg k "${kubernetes}" 'all(.items[]; .status.nodeInfo.kubeletVersion == $k)' > /dev/null
    }
    until_true 600 "every node's kubelet at ${kubernetes}" upgraded
    check_nodes
    check_kubehenge
    check_dual_stack
fi

if [ $# -gt 0 ]; then
    step "while the management cluster is up: $*"
    "$@"
fi

step destroy
destroy_and_check_nothing_left

printf '\nPASS\n'

#!/bin/sh
set -eu

dir=${1:?usage: $0 <directory>}
# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"

: "${TF_VAR_node_memory_mb:=3584}"
export TF_VAR_node_memory_mb
: "${TF_VAR_proxmox_endpoint:?TF_VAR_proxmox_endpoint must be set}"

pve() {
    # shellcheck disable=SC2086 # curl_ca is empty or one option and its argument.
    curl -sS --fail ${curl_ca} -H "Authorization: PVEAPIToken=${TF_VAR_proxmox_api_token}" "${TF_VAR_proxmox_endpoint}/api2/json/$1"
}

inventory() {
    {
        pve cluster/resources?type=vm | jq -r '.data[] | "vm \(.vmid)"'
        pve pools | jq -r '.data[] | "pool \(.poolid)"'
        pve access/users | jq -r '.data[] | "user \(.userid)"'
        pve access/groups | jq -r '.data[] | "group \(.groupid)"'
        pve access/roles | jq -r '.data[] | "role \(.roleid)"'
    } | sort
}

nodes_ready() {
    kubectl get nodes -o json | jq -e --argjson n "$1" '.items | length == $n and all(.[];
        any(.status.conditions[]?; .type == "Ready" and .status == "True"))' > /dev/null
}

etcd_has() {
    nodes=$(kubectl get nodes -o jsonpath='{.items[*].status.addresses[?(@.type=="InternalIP")].address}' | tr ' ' ',')
    talosctl --talosconfig "${dir}/talosconfig" --nodes "${nodes}" get etcdmembers -o json |
        jq -se --argjson n "$1" '[.[].spec.memberID | select(. != null and . != "")] | unique | length == $n' > /dev/null
}

first_vm() {
    vmid=$(jq -r '.vm_ids[0]' "${work}/objects.json")
    node=$(pve cluster/resources?type=vm | jq -r --argjson id "${vmid}" '.data[] | select(.vmid == $id) | .node')
    [ -n "${node}" ] || fail "VM ${vmid} is not on Proxmox VE"
    pve "nodes/${node}/qemu/${vmid}/config" | jq -c --argjson id "${vmid}" '{id: $id, smbios: .data.smbios1,
        macs: [.data | to_entries[] | select(.key | test("^net[0-9]+$")) | .value | capture("=(?<mac>[0-9A-Fa-f:]{17})").mac]}'
}

check_grown() {
    until_true 900 "$1 node(s) Ready" nodes_ready "$1"
    kubectl get nodes -o wide
    until_true 300 "$1 etcd member(s)" etcd_has "$1"
    kubectl get --raw /readyz > /dev/null || fail "the API does not answer"
    server=$(kubectl config view --minify -o jsonpath='{.clusters[0].cluster.server}')
    case "${server}" in
        https://172.20.99.10:*) ;;
        *) fail "the kubeconfig names ${server}, not the cluster's address" ;;
    esac
}

inventory > "${work}/inventory-start"

step "apply with one node"
export TF_VAR_node_count=1
apply_management_cluster
check_grown 1
vm_one=$(first_vm)
echo "the first node: ${vm_one}"

step "the firewall flag set by hand on the first node's network card"
vmid=$(jq -r '.vm_ids[0]' "${work}/objects.json")
pve_node=$(pve cluster/resources?type=vm | jq -r --argjson id "${vmid}" '.data[] | select(.vmid == $id) | .node')
card() { pve "nodes/${pve_node}/qemu/${vmid}/config" | jq -r .data.net0; }
flagged="$(card | sed 's/,firewall=[01]//'),firewall=1"
# shellcheck disable=SC2086 # curl_ca is empty or one option and its argument.
curl -sS --fail ${curl_ca} -H "Authorization: PVEAPIToken=${TF_VAR_proxmox_api_token}" -X PUT --data-urlencode "net0=${flagged}" \
    "${TF_VAR_proxmox_endpoint}/api2/json/nodes/${pve_node}/qemu/${vmid}/config" > /dev/null
card_now=$(card)
[ "${card_now}" = "${flagged}" ] || fail "the card is ${card_now}, not ${flagged}"
flagged_node=$(kubectl get nodes -o jsonpath='{.items[0].metadata.name}')
boot_one=$(kubectl get node "${flagged_node}" -o jsonpath='{.status.nodeInfo.bootID}')

step "apply with three nodes"
export TF_VAR_node_count=3
apply_management_cluster
check_grown 3
vm_three=$(first_vm)
[ "${vm_three}" = "${vm_one}" ] || fail "the first node's VM changed: ${vm_one}, now ${vm_three}"
card_now=$(card)
[ "${card_now}" = "${flagged}" ] || fail "the apply wrote the first node's card: ${flagged}, now ${card_now}"
boot_three=$(kubectl get node "${flagged_node}" -o jsonpath='{.status.nodeInfo.bootID}')
[ "${boot_three}" = "${boot_one}" ] || fail "${flagged_node} restarted: boot ${boot_one}, now ${boot_three}"

step destroy
destroy_and_check_nothing_left
inventory > "${work}/inventory-end"
diff "${work}/inventory-start" "${work}/inventory-end" || fail "Proxmox VE is not as it was"

printf '\nPASS\n'

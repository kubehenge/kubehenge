#!/bin/sh
# End-to-end test of the management cluster growing from one node to three, through the module: apply
# it with one node address, then with three, and check that the first node's VM was kept. A management
# cluster does not shrink, so the test only grows it. A firewall flag set by hand on the first node's
# network card before the second apply has to outlive it, without that node restarting. Then destroy it
# and check that Proxmox VE is left as it was.
#
#   test/e2e/management-grow.sh <directory>
#
# <directory> is as for management-cluster.sh, and must pass node_count and node_memory_mb through to
# management-cluster/ from TF_VAR_node_count and TF_VAR_node_memory_mb. Needs jq and talosctl.
#
# Memory: each node has 3584 MiB (TF_VAR_node_memory_mb, which test/e2e/ci/run.sh sets from
# KUBEHENGE_E2E_MANAGEMENT_MEMORY and this test defaults to the same), so the peak is three nodes,
# 3 x 3584 = 10752 MiB.
set -eu

dir=${1:?usage: $0 <directory>}
# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"

: "${TF_VAR_node_memory_mb:=3584}"
export TF_VAR_node_memory_mb
: "${TF_VAR_proxmox_endpoint:?TF_VAR_proxmox_endpoint must be set}"

# pve <path>: Proxmox VE's API.
pve() {
    # shellcheck disable=SC2086 # curl_ca is empty or one option and its argument.
    curl -sS --fail ${curl_ca} -H "Authorization: PVEAPIToken=${TF_VAR_proxmox_api_token}" "${TF_VAR_proxmox_endpoint}/api2/json/$1"
}

# inventory: every VM, pool, user, group and role of Proxmox VE, one per line.
inventory() {
    {
        pve cluster/resources?type=vm | jq -r '.data[] | "vm \(.vmid)"'
        pve pools | jq -r '.data[] | "pool \(.poolid)"'
        pve access/users | jq -r '.data[] | "user \(.userid)"'
        pve access/groups | jq -r '.data[] | "group \(.groupid)"'
        pve access/roles | jq -r '.data[] | "role \(.roleid)"'
    } | sort
}

# nodes_ready <count>: whether the cluster has exactly that many nodes and each is Ready.
nodes_ready() {
    kubectl get nodes -o json | jq -e --argjson n "$1" '.items | length == $n and all(.[];
        any(.status.conditions[]?; .type == "Ready" and .status == "True"))' > /dev/null
}

# etcd_has <count>: whether that many nodes are etcd members. Talos's etcdmembers resource holds a
# node's own member ID once it has joined, so every node is asked and the IDs are counted.
etcd_has() {
    nodes=$(kubectl get nodes -o jsonpath='{.items[*].status.addresses[?(@.type=="InternalIP")].address}' | tr ' ' ',')
    talosctl --talosconfig "${dir}/talosconfig" --nodes "${nodes}" get etcdmembers -o json |
        jq -se --argjson n "$1" '[.[].spec.memberID | select(. != null and . != "")] | unique | length == $n' > /dev/null
}

# first_vm: the ID, SMBIOS UUID and MAC addresses of the first node's VM. The module lists the VM IDs in node
# order and picks them at random, so the first is not the lowest.
first_vm() {
    vmid=$(jq -r '.vm_ids[0]' "${work}/objects.json")
    node=$(pve cluster/resources?type=vm | jq -r --argjson id "${vmid}" '.data[] | select(.vmid == $id) | .node')
    [ -n "${node}" ] || fail "VM ${vmid} is not on Proxmox VE"
    pve "nodes/${node}/qemu/${vmid}/config" | jq -c --argjson id "${vmid}" '{id: $id, smbios: .data.smbios1,
        macs: [.data | to_entries[] | select(.key | test("^net[0-9]+$")) | .value | capture("=(?<mac>[0-9A-Fa-f:]{17})").mac]}'
}

# check_grown <count>: that many Ready nodes and etcd members, and the API on the cluster's address.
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
# card: the first node's network card as Proxmox VE has it.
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

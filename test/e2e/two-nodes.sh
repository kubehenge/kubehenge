#!/bin/sh
# End-to-end test of a cluster on a Proxmox VE cluster of two nodes, against a running management
# cluster on the first. A cluster on an SDN VNet that only the second node has is taken there and
# refused on the first, as a server-side dry run with kubectl. A k3s cluster kept to the second node
# is cloned there from a template on shared storage and comes up across the nodes' common network;
# kept to the first, every machine replaced moves there, since a placement holds for the VMs created
# after it; and with the second node down, Kubehenge leaves it out of the cluster's placement, so
# that the cluster, let onto every node again, keeps to the one online and grows there. With the
# second node back, it has that node in its placement again. Its control plane is in Proxmox VE HA
# until a StorageClass on storage local to each node is added, which takes it out. A worker moved
# live to the second node then gets that node's zone label, and a new volume of that class is made
# there. With the class removed, the control plane is in HA again, and nothing of the cluster is left
# once it is deleted.
#
#   test/e2e/two-nodes.sh
#
# KUBECONFIG points at the management cluster. KUBEHENGE_PROXMOX_URL and KUBEHENGE_PROXMOX_TOKEN
# reach Proxmox VE with rights to inspect everything and to migrate VMs; KUBEHENGE_PROXMOX_CA is
# the API's CA if the system does not trust it. Network, as for workload-cluster.sh: KUBEHENGE_E2E_BRIDGE,
# KUBEHENGE_E2E_PREFIX, KUBEHENGE_E2E_GATEWAY, KUBEHENGE_E2E_DNS; the cluster's node addresses, at
# least four, and virtual IP: KUBEHENGE_E2E_ADDRESSES, KUBEHENGE_E2E_ENDPOINT. KUBEHENGE_E2E_NODES
# names the two nodes, the first the management cluster's, and KUBEHENGE_E2E_SHARED_STORAGE a
# storage both share, holding the k3s template. KUBEHENGE_E2E_VNET is a VNet in a zone on the second
# node alone, listed in the management cluster's workload_bridges. KUBEHENGE_E2E_VERSION is the k3s
# version. KUBEHENGE_E2E_LOCAL_STORAGE is a storage each node has of its own, local by default.
# KUBEHENGE_E2E_DOWN is a command that takes the second node out of the Proxmox VE cluster, the
# first keeping quorum on its own, and KUBEHENGE_E2E_UP one that brings it back: a cluster is
# deleted only with every node online, where node-local volumes of its may be left.
# KUBEHENGE_E2E_API_DOWN is a command that leaves the first node's API not answering the guests and
# the test, the second node's and the cluster's membership kept, KUBEHENGE_E2E_API_UP one that undoes
# it, and KUBEHENGE_E2E_API_FALLBACK_URL the second node's API address, which the test reads Proxmox
# VE at meanwhile. The management cluster was applied with that address as a fallback.
set -eu

: "${KUBECONFIG:?KUBECONFIG must point at the management cluster}"
: "${KUBEHENGE_PROXMOX_URL:?}" "${KUBEHENGE_PROXMOX_TOKEN:?}"
: "${KUBEHENGE_E2E_BRIDGE:?}" "${KUBEHENGE_E2E_PREFIX:?}" "${KUBEHENGE_E2E_GATEWAY:?}" "${KUBEHENGE_E2E_DNS:?}"
: "${KUBEHENGE_E2E_ADDRESSES:?}" "${KUBEHENGE_E2E_ENDPOINT:?}" "${KUBEHENGE_E2E_VERSION:?}"
: "${KUBEHENGE_E2E_VNET:?}" "${KUBEHENGE_E2E_NODES:?}" "${KUBEHENGE_E2E_SHARED_STORAGE:?}" "${KUBEHENGE_E2E_DOWN:?}" "${KUBEHENGE_E2E_UP:?}"
: "${KUBEHENGE_E2E_API_DOWN:?}" "${KUBEHENGE_E2E_API_UP:?}" "${KUBEHENGE_E2E_API_FALLBACK_URL:?}"

# shellcheck source=common.sh
. "$(dirname "$0")/common.sh"

first=${KUBEHENGE_E2E_NODES%%,*}
second=${KUBEHENGE_E2E_NODES#*,}
local_storage=${KUBEHENGE_E2E_LOCAL_STORAGE:-local}
[ -n "${first}" ] && [ -n "${second}" ] && [ "${first}" != "${second}" ] && [ "${second#*,}" = "${second}" ] ||
    fail "KUBEHENGE_E2E_NODES names two nodes, not ${KUBEHENGE_E2E_NODES}"
vnet=${KUBEHENGE_E2E_VNET}

work=$(mktemp -d)
ns=e2e-nodes-$(head -c 4 /dev/urandom | od -An -tx1 | tr -d ' \n')
cleanup() {
    status=$?
    if [ "${status}" -ne 0 ]; then
        printf '\nleaving the cluster in %s for inspection; delete it with: kubectl -n %s annotate clusters --all kubehenge.dev/allow-deletion=true && kubectl delete namespace %s\n' "${ns}" "${ns}" "${ns}"
    fi
    rm -rf "${work}"
}
trap cleanup EXIT

curl_ca=
[ -n "${KUBEHENGE_PROXMOX_CA:-}" ] && curl_ca="--cacert ${KUBEHENGE_PROXMOX_CA}"
pve_url=${KUBEHENGE_PROXMOX_URL}
# shellcheck disable=SC2086 # curl_ca is empty or one option and its argument.
pve() { curl -sS --fail ${curl_ca} -H "Authorization: PVEAPIToken=${KUBEHENGE_PROXMOX_TOKEN}" "$@"; }
pve_get() { pve "${pve_url}/api2/json/$1"; }
json_list() { printf '%s' "$1" | jq -R 'split(",")'; }
workload() { KUBECONFIG="${work}/nodes" kubectl --request-timeout=20s "$@"; }

controller=$(controller_token)
# members_are_both: whether /cluster/config/nodes, read with the controller's token as the controller
# reads it, names the two nodes. It tells a node that is down from one that was removed.
members_are_both() {
    # shellcheck disable=SC2086 # curl_ca is empty or one option and its argument.
    answer=$(curl -sS --fail ${curl_ca} -H "Authorization: PVEAPIToken=${controller}" "${pve_url}/api2/json/cluster/config/nodes") || return 1
    seen=$(printf '%s' "${answer}" | jq -r '[.data[].node] | sort | join(",")')
    [ "${seen}" = "$(printf '%s\n%s\n' "${first}" "${second}" | sort | paste -sd, -)" ]
}

# vms_on: the nodes the cluster's VMs run on, the volume owner aside, sorted and without repeats.
vms_on() {
    pve_get "cluster/resources?type=vm" |
        jq -r --arg p "/${ns}." '[.data[] | select((.pool // "" | contains($p)) and .template != 1 and .status == "running") | .node] | unique | join(",")'
}
# all_on <node>: whether every machine of the cluster is on that node, up to date and ready.
all_on() {
    # shellcheck disable=SC2310 # polled; no answer is not every machine there.
    on=$(vms_on) || return 1
    [ "${on}" = "$1" ] || return 1
    kubectl -n "${ns}" get cluster/nodes -o json |
        jq -e '.status.controlPlane as $c | .status.workers as $w | $c.replicas == $c.desiredReplicas and $c.upToDateReplicas == $c.replicas and $c.readyReplicas == $c.replicas
            and $w.replicas == $w.desiredReplicas and $w.upToDateReplicas == $w.replicas and $w.readyReplicas == $w.replicas
            and ([.spec.topology.workers.machineDeployments[].replicas] | add) == $w.desiredReplicas' > /dev/null
}
online_nodes() { kubectl -n "${ns}" get cluster/nodes -o jsonpath='{.metadata.annotations.kubehenge\.dev/online-nodes}'; }
online_are() {
    # shellcheck disable=SC2310 # polled; no answer is not the nodes looked for.
    now=$(online_nodes) || return 1
    [ "${now}" = "$1" ]
}
# placed_with <node>: whether the cluster's placement holds the node, with room for its largest
# machine.
placed_with() {
    # shellcheck disable=SC2310 # polled; no answer is not the placement looked for.
    state=$(kubectl -n "${ns}" get cluster/nodes -o json) || return 1
    printf '%s' "${state}" | jq -e --arg node "$1" '(.metadata.annotations["kubehenge.dev/online-nodes"] // "" | split(",") | index($node))
        and (any(.status.conditions[]?; .type == "NodesLackMemory" and .status == "True") | not)' > /dev/null
}
# free_at_least <node> <MiB>: whether Proxmox VE reports that much memory free on the node.
free_at_least() {
    # shellcheck disable=SC2310 # polled; no answer is not the memory looked for.
    nodes=$(pve_get nodes) || return 1
    printf '%s' "${nodes}" | jq -e --arg n "$1" --argjson mib "$2" \
        'any(.data[]; .node == $n and .maxmem > 0 and (.maxmem - .mem) / 1048576 >= $mib)' > /dev/null
}
nodes_ready() {
    # shellcheck disable=SC2310 # polled; no answer is no node ready.
    n=$(workload get nodes -o json | jq '[.items[] | select(any(.status.conditions[]; .type == "Ready" and .status == "True"))] | length') || return 1
    [ "${n}" = "$1" ]
}
# nodes_initialised <count>: whether that many nodes are Ready with the provider ID and without the taint the cloud controller manager lifts.
nodes_initialised() {
    # shellcheck disable=SC2310 # polled; no answer is no node initialised.
    nodes=$(workload get nodes -o json) || return 1
    n=$(printf '%s' "${nodes}" | jq '[.items[] | select(.spec.providerID != null and any(.status.conditions[]; .type == "Ready" and .status == "True")
        and (any(.spec.taints[]?; .key == "node.cloudprovider.kubernetes.io/uninitialized") | not))] | length') || return 1
    [ "${n}" = "$1" ]
}
# ha_of <resources|rules>: the cluster's HA objects, as a JSON list.
ha_of() {
    pve_get "cluster/ha/$1" | jq -c --arg p "/${ns}." '[.data[] | select(.comment // "" | contains($p))]'
}
# ha_on <node>: whether HA holds the control plane's VM, on that node, and one rule keeps it there.
ha_on() {
    # shellcheck disable=SC2310 # polled; no answer is not HA on that node.
    resources=$(ha_of resources) && rules=$(ha_of rules) && vms=$(pve_get "cluster/resources?type=vm") || return 1
    printf '%s' "${vms}" | jq -e --argjson res "${resources}" --argjson rules "${rules}" --arg n "$1" '($res | length) == 1
        and ($rules | map([.type, .resources, .nodes])) == [["node-affinity", $res[0].sid, $n]]
        and any(.data[]; "vm:\(.vmid)" == $res[0].sid and .node == $n)' > /dev/null
}
# ha_holds <resources|rules> <count>: whether the cluster has that many of them.
ha_holds() {
    # shellcheck disable=SC2310 # polled; no answer is not the count looked for.
    list=$(ha_of "$1") || return 1
    printf '%s' "${list}" | jq -e --argjson n "$2" 'length == $n' > /dev/null
}
# ha_waits_for <reason>: whether the cluster says its HA waits for that reason.
ha_waits_for() {
    # shellcheck disable=SC2310 # polled; no answer is not the reason looked for.
    seen=$(kubectl -n "${ns}" get cluster/nodes -o jsonpath='{.status.conditions[?(@.type=="HARulesPending")].reason}') || return 1
    [ "${seen}" = "$1" ]
}
# allow <JSON list of nodes, or null>: keeps the cluster to the nodes, or lets it onto every node.
allow() {
    variables=$(kubectl -n "${ns}" get cluster/nodes -o json |
        jq -c --argjson nodes "$1" '.spec.topology.variables | map(select(.name != "allowedNodes")) + (if $nodes == null then [] else [{name: "allowedNodes", value: $nodes}] end)')
    webhook_retried kubectl -n "${ns}" patch cluster/nodes --type=json -p "[{\"op\": \"replace\", \"path\": \"/spec/topology/variables\", \"value\": ${variables}}]"
}

# volume_pod <name> [class] [node]: a claim and a pod that mounts it, in the namespace default.
volume_pod() {
    workload apply -f - << EOF
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: $1
  namespace: default
spec:
  ${2:+storageClassName: $2}
  accessModes: [ReadWriteOnce]
  resources:
    requests:
      storage: 1Gi
---
apiVersion: v1
kind: Pod
metadata:
  name: $1
  namespace: default
spec:
  nodeSelector: {${3:+kubernetes.io/hostname: $3}}
  securityContext:
    runAsNonRoot: true
    runAsUser: 65532
    fsGroup: 65532
    seccompProfile:
      type: RuntimeDefault
  containers:
    - name: pause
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
        claimName: $1
EOF
}
# migrate <from> <to>: moves the VM ${vmid} live, its disks on shared storage.
migrate() {
    # Proxmox VE answers 500 without starting the task when another one ends at that moment.
    task=$(pve --retry 3 --retry-delay 2 -X POST --data-urlencode "target=$2" --data-urlencode online=1 "${pve_url}/api2/json/nodes/$1/qemu/${vmid}/migrate" |
        jq -r '.data | @uri')
    until_true 300 "VM ${vmid} migrated to $2" task_done "$1"
}
# task_done <node>: whether the task has ended, which fails the test unless it ended well.
task_done() {
    # shellcheck disable=SC2310 # polled; no answer is a task still running.
    seen=$(pve_get "nodes/$1/tasks/${task}/status") || return 1
    printf '%s' "${seen}" | jq -e '.data.status == "stopped"' > /dev/null || return 1
    printf '%s' "${seen}" | jq -e '.data.exitstatus | test("^(OK|WARNINGS)")' > /dev/null || fail "moving VM ${vmid} failed: ${seen}"
}
# zone_is <node>: whether the worker's zone label names that Proxmox VE node, with the CSI plugin
# restarted since it changed.
zone_is() {
    # shellcheck disable=SC2310 # polled; no answer is not the zone looked for.
    node_json=$(workload get node "${worker_node}" -o json) || return 1
    seen=$(printf '%s' "${node_json}" | jq -c '.metadata | [.labels["topology.kubernetes.io/zone"], .annotations["kubehenge.dev/csi-restart-due"]]')
    [ "${seen}" = "[\"$1\",null]" ]
}

# The control plane is the cluster's largest machine. A node joins the placement with a tenth more
# memory free than that.
control_plane_mib=4096
join_mib=$((control_plane_mib + control_plane_mib / 10))

step "the Proxmox VE cluster's members, as the controller's token reads them"
# shellcheck disable=SC2310 # its failure is the message.
members_are_both || fail "/cluster/config/nodes names ${seen:-nothing}, not ${first} and ${second}"

addresses=$(json_list "${KUBEHENGE_E2E_ADDRESSES}")
dns_servers=$(json_list "${KUBEHENGE_E2E_DNS}")
# cluster_manifest <bridge or VNet> <node>: the cluster, attached to it and kept to the node.
cluster_manifest() {
    cat << EOF
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: nodes
  namespace: ${ns}
spec:
  topology:
    classRef:
      name: kubehenge-k3s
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
${own_registry}
      - name: controlPlaneEndpoint
        value: ${KUBEHENGE_E2E_ENDPOINT}
      - name: network
        value:
          bridge: $1
          addresses: ${addresses}
          prefix: ${KUBEHENGE_E2E_PREFIX}
          gateway: ${KUBEHENGE_E2E_GATEWAY}
          dnsServers: ${dns_servers}
      - name: storage
        value: ${KUBEHENGE_E2E_SHARED_STORAGE}
      - name: allowedNodes
        value: ["$2"]
      - name: controlPlaneMachine
        value: {cores: ${KUBEHENGE_E2E_CONTROL_PLANE_CORES:-2}, memoryMiB: ${control_plane_mib}}
      - name: workerMachine
        value: {cores: 2, memoryMiB: 1024}
EOF
}

step "a cluster on VNet ${vnet}, which ${first} lacks, is taken on ${second} and refused on ${first}"
kubectl create namespace "${ns}"
cluster_manifest "${vnet}" "${second}" > "${work}/cluster.yaml"
webhook_retried kubectl create --dry-run=server -f "${work}/cluster.yaml"
cluster_manifest "${vnet}" "${first}" > "${work}/cluster.yaml"
# shellcheck disable=SC2310 # the refusal is what the test reads.
if answer=$(webhook_retried kubectl create --dry-run=server -f "${work}/cluster.yaml" 2>&1); then
    fail "a cluster kept to ${first} on VNet ${vnet} was accepted: ${answer}"
fi
case "${answer}" in
    *"VNet ${vnet} is on ${second}, not on the nodes this cluster may use (${first})"*) ;;
    *) fail "a cluster kept to ${first} on VNet ${vnet} was refused with: ${answer}" ;;
esac

step "a k3s cluster kept to ${second}, cloned there from ${KUBEHENGE_E2E_SHARED_STORAGE}"
cluster_manifest "${KUBEHENGE_E2E_BRIDGE}" "${second}" > "${work}/cluster.yaml"
webhook_retried kubectl apply -f "${work}/cluster.yaml"
kubectl -n "${ns}" wait --for=condition=Available cluster/nodes --timeout=40m
kubectl -n "${ns}" get secret nodes-kubeconfig -o jsonpath='{.data.value}' | base64 -d > "${work}/nodes"
until_true 600 "every machine on ${second}" all_on "${second}"
until_true 600 "the control plane in HA, kept to ${second}" ha_on "${second}"
until_true 600 "both nodes ready" nodes_ready 2

step "kept to ${first}, every machine replaced moves there"
allow "[\"${first}\"]"
# The VMs running stay where they are; those that replace them go to the nodes allowed now. Each
# control plane and pool is rolled out as clusterctl's rollout restart does.
now=$(date -u +%Y-%m-%dT%H:%M:%SZ)
control_plane=$(kubectl -n "${ns}" get cluster/nodes -o jsonpath='{.spec.controlPlaneRef.name}')
webhook_retried kubectl -n "${ns}" patch kthreescontrolplane "${control_plane}" --type=merge -p "{\"spec\": {\"rolloutAfter\": \"${now}\"}}"
for deployment in $(kubectl -n "${ns}" get machinedeployments -l cluster.x-k8s.io/cluster-name=nodes -o name); do
    webhook_retried kubectl -n "${ns}" patch "${deployment}" --type=merge -p "{\"spec\": {\"rollout\": {\"after\": \"${now}\"}}}"
done
until_true 2400 "every machine on ${first}" all_on "${first}"
until_true 600 "the new control plane in HA, kept to ${first}" ha_on "${first}"
until_true 600 "both nodes ready" nodes_ready 2

step "with ${first}'s API not answering, the cluster grows by a worker with a volume"
sh -c "${KUBEHENGE_E2E_API_DOWN}"
pve_url=${KUBEHENGE_E2E_API_FALLBACK_URL}
webhook_retried kubectl -n "${ns}" patch cluster/nodes --type=json -p '[{"op": "replace", "path": "/spec/topology/workers/machineDeployments/0/replicas", "value": 2}]'
# A VM for the new machine (Cluster API's Proxmox VE provider), on the node the placer chose (the controller).
until_true 2400 "every machine, the new worker too, on ${first}" all_on "${first}"
# The cloud controller manager initialises the new node.
until_true 600 "three nodes initialised" nodes_initialised 3
# The CSI plugin makes and attaches a volume.
volume_pod e2e-failover
workload -n default wait --for=condition=Ready pod/e2e-failover --timeout=10m
workload -n default delete pod/e2e-failover pvc/e2e-failover --wait --timeout=5m
webhook_retried kubectl -n "${ns}" patch cluster/nodes --type=json -p '[{"op": "replace", "path": "/spec/topology/workers/machineDeployments/0/replicas", "value": 1}]'
until_true 1200 "the extra worker gone" all_on "${first}"
until_true 600 "both nodes ready" nodes_ready 2
sh -c "${KUBEHENGE_E2E_API_UP}"
pve_url=${KUBEHENGE_PROXMOX_URL}

step "with ${second} down, the cluster let onto every node keeps to ${first} and grows there"
sh -c "${KUBEHENGE_E2E_DOWN}"
until_true 300 "${second} left out of the cluster's placement" online_are "${first}"
# shellcheck disable=SC2310 # as above.
members_are_both || fail "with ${second} down, /cluster/config/nodes names ${seen:-nothing}, not ${first} and ${second}"
allow null
webhook_retried kubectl -n "${ns}" patch cluster/nodes --type=json -p '[{"op": "replace", "path": "/spec/topology/workers/machineDeployments/0/replicas", "value": 2}]'
until_true 2400 "every machine, the new worker too, on ${first}" all_on "${first}"
until_true 600 "three nodes ready" nodes_ready 3
until_true 300 "the HA rule keeping the control plane to nodes gone" ha_holds rules 0
until_true 60 "the control plane still in HA" ha_holds resources 1

step "${second} back in the cluster's placement"
sh -c "${KUBEHENGE_E2E_UP}"
until_true 600 "${join_mib} MiB free on ${second} as it reports itself" free_at_least "${second}" "${join_mib}"
# Whether the first node stays in the placement depends on its own free memory, which in CI is a
# runner that also holds the second node. Only the second node's return is checked.
until_true 300 "${second} back in the cluster's placement" placed_with "${second}"

step "a StorageClass on ${local_storage}, local to each node, takes the control plane out of HA"
set_variable nodes storageClasses "[{\"name\":\"local\",\"storage\":\"${local_storage}\"}]"
until_true 600 "the cluster kept out of HA for its local storage" ha_waits_for LocalStorage
until_true 60 "the cluster's HA resources gone" ha_holds resources 0
until_true 900 "the StorageClass local" workload get storageclass local

step "the worker moved live to ${second}: its zone follows, and a new volume on ${local_storage} is made there"
machine=$(kubectl -n "${ns}" get machines -l cluster.x-k8s.io/deployment-name -o json | jq -c '.items[0]')
worker_node=$(printf '%s' "${machine}" | jq -r .status.nodeRef.name)
infra=$(printf '%s' "${machine}" | jq -r .spec.infrastructureRef.name)
vmid=$(kubectl -n "${ns}" get proxmoxmachine "${infra}" -o jsonpath='{.spec.virtualMachineID}')
migrate "${first}" "${second}"
until_true 120 "${worker_node} in zone ${second} after its VM moved there" zone_is "${second}"
volume_pod e2e-moved local "${worker_node}"
workload -n default wait --for=condition=Ready pod/e2e-moved --timeout=5m
pv=$(workload -n default get pvc e2e-moved -o jsonpath='{.spec.volumeName}')
volume=$(workload get pv "${pv}" -o jsonpath='{.spec.csi.volumeHandle}')
zone=$(printf '%s' "${volume}" | cut -d/ -f2)
[ "${zone}" = "${second}" ] || fail "the volume made after the move is ${volume}, not on ${second}"
workload -n default delete pod/e2e-moved pvc/e2e-moved --wait --timeout=5m
# A volume on the node's own storage, still attached, would hold the VM there.
workload wait --for=delete "pv/${pv}" --timeout=10m
migrate "${second}" "${first}"
until_true 120 "${worker_node} in zone ${first} after its VM moved back" zone_is "${first}"
until_true 600 "every node ready" nodes_ready 3

step "the StorageClass removed, the control plane back in HA, and the cluster deleted"
set_variable nodes storageClasses '[]'
until_true 600 "the control plane back in HA" ha_holds resources 1
webhook_retried kubectl -n "${ns}" annotate cluster/nodes kubehenge.dev/allow-deletion=true > /dev/null
webhook_retried kubectl -n "${ns}" delete cluster/nodes --wait --timeout=30m
left=$(pve_get "cluster/resources?type=vm" | jq --arg p "/${ns}." '[.data[] | select(.pool // "" | contains($p))] | length')
[ "${left}" = 0 ] || fail "VMs of the cluster are still there"
pools=$(pve_get pools)
printf '%s' "${pools}" | jq -e --arg p "/${ns}." '[.data[] | select(.poolid | contains($p))] | length == 0' > /dev/null ||
    fail "the cluster's pool is still there"
until_true 60 "the cluster's HA resources gone" ha_holds resources 0
until_true 60 "the cluster's HA rules gone" ha_holds rules 0
kubectl delete namespace "${ns}" --wait --timeout=5m

printf '\nPASS\n'

#!/bin/sh
# End-to-end test of the management cluster on a Proxmox VE host: apply, check that Talos, Kubernetes
# and every Cluster API provider come up, destroy, and check that nothing is left on Proxmox VE.
#
#   test/e2e/management-cluster.sh <directory> [command...]
#
# <directory> is a Terraform/OpenTofu root configuration that applies management-cluster/ (directly,
# with a terraform.tfvars, or as a module) and passes on its kubeconfig and proxmox_objects outputs.
# TF_VAR_proxmox_api_token must be set; it is also used to inspect Proxmox VE after the destroy.
# TOFU selects the binary (default tofu). A command given after the directory runs once the checks
# pass and before the destroy, with KUBECONFIG set to the management cluster's; the test fails if it
# does, and what it creates has to be gone again for the check after the destroy to pass. With
# TF_VAR_mtu set, which <directory> passes on as the module's mtu, it also checks a pod's MTU and a
# large download from a pod.
set -eu

dir=${1:?usage: $0 <directory> [command...]}
shift
# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"

# check_mtu: a pod's MTU is the VMs' less the 50 bytes of Flannel's VXLAN, which takes it from the
# node's interface, and a download of megabytes from Proxmox VE, whose bridge may carry more, arrives.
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

if [ $# -gt 0 ]; then
    step "while the management cluster is up: $*"
    "$@"
fi

step destroy
destroy_and_check_nothing_left

printf '\nPASS\n'

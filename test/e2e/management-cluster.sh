#!/bin/sh
set -eu

dir=${1:?usage: $0 <directory> [command...]}
shift
# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"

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

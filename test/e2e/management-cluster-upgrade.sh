#!/bin/sh
# End-to-end test of upgrading the management cluster in place: create it on older Talos, Kubernetes
# and provider versions, apply the tested set, and check that the same VMs now run the new versions
# with every provider ready, and that the providers of distributions no cluster uses stay scaled to
# zero across their upgrade. Then destroy and check that nothing is left on Proxmox VE.
#
#   test/e2e/management-cluster-upgrade.sh <directory>
#
# <directory> is as for management-cluster.sh, and must pass version_overrides, provider_images and
# provider_manifests through to management-cluster/ from TF_VAR_version_overrides,
# TF_VAR_provider_images and TF_VAR_provider_manifests.
set -eu

dir=${1:?usage: $0 <directory>}
# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"

# One step back on each axis: a Talos patch, a Kubernetes minor, and the providers of
# providers-behind.sh, which lib.sh sources. The tested set's Talos and Kubernetes are read below, and a provider's
# against it.
new_talos=$(tested_version talos)
new_kubernetes=$(tested_version kubernetes)

step "apply the older versions"
TF_VAR_version_overrides=$(printf '%s' "${behind_versions}" | jq -c '. + {talos: "v1.14.3", kubernetes: "v1.36.5"}')
export TF_VAR_version_overrides TF_VAR_provider_images="${behind_images}" TF_VAR_provider_manifests="${behind_manifests}"
apply_management_cluster
check_nodes
check_providers
vms_before=$(jq -c '.vm_ids | sort' "${work}/objects.json")
# shellcheck disable=SC2086 # one provider per word
check_providers_behind ${behind_names_all}
# No cluster uses a distribution, so Kubehenge's controller keeps its providers scaled to zero; the
# kubeadm ones move to the new Cluster API release below and must stay at zero through it.
classes="kubehenge-kubeadm kubehenge-rke2 kubehenge-k3s"
for class in ${classes}; do
    until_true 300 "${class}'s providers idle" providers_idle "${class}"
done

step "upgrade to the tested set"
# shellcheck disable=SC2090 # JSON for OpenTofu, not shell words
export TF_VAR_version_overrides='{}' TF_VAR_provider_images='{}' TF_VAR_provider_manifests='{}'
record_versions > "${work}/versions.tsv" &
apply_management_cluster
touch "${work}/versions.stop"
wait
check_nodes
check_providers
check_topology_and_tls
for class in ${classes}; do
    until_true 300 "${class}'s providers idle after their upgrade" providers_idle "${class}"
done

step "same VMs, new versions"
vms_after=$(jq -c '.vm_ids | sort' "${work}/objects.json")
[ "${vms_after}" = "${vms_before}" ] || fail 'the upgrade replaced VMs'
kubectl get nodes -o json | jq -e --arg t "Talos (${new_talos})" '[.items[].status.nodeInfo.osImage] | all(. == $t)' > /dev/null ||
    fail "nodes do not all run Talos ${new_talos}"
kubectl get nodes -o json | jq -e --arg k "${new_kubernetes}" '[.items[].status.nodeInfo.kubeletVersion] | all(. == $k)' > /dev/null ||
    fail "kubelets are not all at ${new_kubernetes}"
kubectl version -o json | jq -e --arg k "${new_kubernetes}" '.serverVersion.gitVersion == $k' > /dev/null ||
    fail "the API server is not at ${new_kubernetes}"
# The providers of distributions no cluster uses are scaled to zero, and upgrade all the same.
# shellcheck disable=SC2086 # one provider per word
check_providers_upgraded ${behind_names_all}
# Only this lane records the versions while the upgrade applies.
upgraded_promptly cluster-api kubeadm proxmox rke2 k3s in-cluster helm
check_capmox_privileges

step destroy
destroy_and_check_nothing_left

printf '\nPASS\n'

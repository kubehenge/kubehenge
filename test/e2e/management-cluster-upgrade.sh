#!/bin/sh
set -eu

dir=${1:?usage: $0 <directory>}
# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"

new_talos=$(tested_version talos)
new_kubernetes=$(tested_version kubernetes)

step "apply the older versions"
TF_VAR_version_overrides=$(printf '%s' "${behind_versions}" | jq -c --arg k "${behind_kubernetes}" '. + {talos: "v1.14.3", kubernetes: $k}')
export TF_VAR_version_overrides TF_VAR_provider_images="${behind_images}" TF_VAR_provider_manifests="${behind_manifests}"
apply_management_cluster
check_nodes
check_providers
vms_before=$(jq -c '.vm_ids | sort' "${work}/objects.json")
# shellcheck disable=SC2086 # one provider per word
check_providers_behind ${behind_names_all}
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
# shellcheck disable=SC2086 # one provider per word
check_providers_upgraded ${behind_names_all}
upgraded_promptly cluster-api kubeadm proxmox rke2 k3s in-cluster helm
check_capmox_privileges

step destroy
destroy_and_check_nothing_left

printf '\nPASS\n'

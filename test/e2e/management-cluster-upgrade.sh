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

# One step back on each axis: a Talos patch, a Kubernetes minor, a Cluster API minor, and the release
# before the tested one of every other provider. Kubehenge's two Talos providers have no earlier
# release, so they are the only ones that stay at the tested set. The providers held back bring their images and their files' digests, as anyone holding one back
# must.
# shellcheck disable=SC2089,SC2090 # JSON for OpenTofu, not shell words
old='{"talos":"v1.14.3","kubernetes":"v1.36.5","cluster_api":"v1.13.7","capmox":"v0.9.0","rke2":"v0.27.2","k3s":"v0.5.0","ipam_in_cluster":"v1.1.0","helm_addon":"v0.6.4"}'
# shellcheck disable=SC2089,SC2090 # JSON for OpenTofu, not shell words
old_images='{
  "CoreProvider/cluster-api": "registry.k8s.io/cluster-api/cluster-api-controller:v1.13.7@sha256:330bd56c8bec177bcb91b3a160ff642b45d001f53e10c4fca887b0c04c348d91",
  "BootstrapProvider/kubeadm": "registry.k8s.io/cluster-api/kubeadm-bootstrap-controller:v1.13.7@sha256:1d8ae4cdce642bb934ea5be71066c28709d5fc77969bf81a24c1d324fe787397",
  "ControlPlaneProvider/kubeadm": "registry.k8s.io/cluster-api/kubeadm-control-plane-controller:v1.13.7@sha256:67f55e8a0f6f4c90a2d4a599d632dbc27f6b7d92cd5f1f5e2af7e3106b9382ad",
  "InfrastructureProvider/proxmox": "ghcr.io/ionos-cloud/cluster-api-provider-proxmox:v0.9.0@sha256:373c72cad3ea2bcb10dd7644c37eccb19039c02f586faee994d9c46087a347b5",
  "BootstrapProvider/rke2": "ghcr.io/rancher/cluster-api-provider-rke2-bootstrap:v0.27.2@sha256:314b5993c8534608a92e479e886892f4091b7f956373d8c74bff67c549768702",
  "ControlPlaneProvider/rke2": "ghcr.io/rancher/cluster-api-provider-rke2-controlplane:v0.27.2@sha256:9745a1aa154d86b78d8b5eb7ea685f1091b5b361c00f65fe02a983cac3898ec2",
  "BootstrapProvider/k3s": "ghcr.io/k3s-io/cluster-api-k3s/bootstrap-controller:v0.5.0@sha256:96fb0622640e0eba2f11b5fff919c4bae6829e2225c31c8e34d5a2b81760d94c",
  "ControlPlaneProvider/k3s": "ghcr.io/k3s-io/cluster-api-k3s/controlplane-controller:v0.5.0@sha256:35200f224612caca2153e6f6bafce25f83440917d0e3b51eb2ad701cdfe13ab6",
  "IPAMProvider/in-cluster": "registry.k8s.io/capi-ipam-ic/cluster-api-ipam-in-cluster-controller:v1.1.0@sha256:8bf151f2cbae3aae56790b10fd2770c0064e15e4173f5f16b621e66fd4b13a55",
  "AddonProvider/helm": "registry.k8s.io/cluster-api-helm/cluster-api-helm-controller:v0.6.4@sha256:97d2a86f8e35d23bb4656b26f4564b35f109e47a0dc4860b71089e52eb6e6a24"
}'
# shellcheck disable=SC2089,SC2090 # JSON for OpenTofu, not shell words
old_manifests='{
  "kubernetes-sigs/cluster-api/releases/download/v1.13.7/metadata.yaml": "20ffd682bfc50ab5193aa14ba55222ba390f9204ccf6a0dd2d52c4a3c4fb004f",
  "kubernetes-sigs/cluster-api/releases/download/v1.13.7/core-components.yaml": "268007c14fd9c6e5e790dc5274ab2befd2bab02761261d2860dc47756a7a20f2",
  "kubernetes-sigs/cluster-api/releases/download/v1.13.7/bootstrap-components.yaml": "7ee336e138208949f9b772895ec35adb9f5694012d2a4d82c04f0106f0eb1f94",
  "kubernetes-sigs/cluster-api/releases/download/v1.13.7/control-plane-components.yaml": "1988d462cf5d6abb77ae105eaaf230b5a20e01587067bbc5b602b2f1026f21e1",
  "ionos-cloud/cluster-api-provider-proxmox/releases/download/v0.9.0/metadata.yaml": "df2916a79503ac053f6a9866a8de025e780e24d6d472f00f59f84898b5a1c572",
  "ionos-cloud/cluster-api-provider-proxmox/releases/download/v0.9.0/infrastructure-components.yaml": "43b229d747ffb0adee67d4c3a4be20859779332fcaaf8d195205e1e41e53028f",
  "rancher/cluster-api-provider-rke2/releases/download/v0.27.2/metadata.yaml": "dc75670ce2d929e00c1b6cf1f2f91e0ad7c0e9b4637df101b2bb884ef8c74e0d",
  "rancher/cluster-api-provider-rke2/releases/download/v0.27.2/bootstrap-components.yaml": "0ba4c73bfe335bfa1b8a277b4df5f35e9a475f47f93038809010a1dc111063a2",
  "rancher/cluster-api-provider-rke2/releases/download/v0.27.2/control-plane-components.yaml": "f47336d0d34e6c96797d633470c7566973ba5b86925791fa68cbf60add607378",
  "k3s-io/cluster-api-k3s/releases/download/v0.5.0/metadata.yaml": "c53705b9d79ab9fc70c95b19cd4104bc07a65305e4c8f752ca42153c84225cb6",
  "k3s-io/cluster-api-k3s/releases/download/v0.5.0/bootstrap-components.yaml": "ed311227fd133dbdfccaad643f0c68c12c06f9bfec75221d57dffcefc8936a26",
  "k3s-io/cluster-api-k3s/releases/download/v0.5.0/control-plane-components.yaml": "9032b67bb1a2642f967c00763ca3706ee0eaea34e855e646f0fec452e838b624",
  "kubernetes-sigs/cluster-api-ipam-provider-in-cluster/releases/download/v1.1.0/metadata.yaml": "eb280ab315f478324973a7b65739a655d57e3c22a1356efd9f5127534d3502b7",
  "kubernetes-sigs/cluster-api-ipam-provider-in-cluster/releases/download/v1.1.0/ipam-components.yaml": "042a8f1dc4f8dab05e48f8550457058828e362c4bfc1ac61bad2688a18b626e1",
  "kubernetes-sigs/cluster-api-addon-provider-helm/releases/download/v0.6.4/metadata.yaml": "d50a44ee0db2f0368699d15ff011b9b5a61d9969483de1c4f6e4e6046390530f",
  "kubernetes-sigs/cluster-api-addon-provider-helm/releases/download/v0.6.4/addon-components.yaml": "a70f4eb77eac626231daca1e2a046b4b069bb84320efa327cc8c56a9c4ca03e6"
}'
# The tested set's versions; the same names also map to the providers' repositories there.
new_talos=$(sed -n 's/^ *talos *= *"\(v[0-9][^"]*\)"/\1/p' "$(dirname "$0")/../../management-cluster/versions.tf")
new_kubernetes=$(sed -n 's/^ *kubernetes *= *"\(v[0-9][^"]*\)"/\1/p' "$(dirname "$0")/../../management-cluster/versions.tf")
new_cluster_api=$(sed -n 's/^ *cluster_api *= *"\(v[0-9][^"]*\)"/\1/p' "$(dirname "$0")/../../management-cluster/versions.tf")
new_capmox=$(sed -n 's/^ *capmox *= *"\(v[0-9][^"]*\)"/\1/p' "$(dirname "$0")/../../management-cluster/versions.tf")
new_rke2=$(sed -n 's/^ *rke2 *= *"\(v[0-9][^"]*\)"/\1/p' "$(dirname "$0")/../../management-cluster/versions.tf")
new_k3s=$(sed -n 's/^ *k3s *= *"\(v[0-9][^"]*\)"/\1/p' "$(dirname "$0")/../../management-cluster/versions.tf")
new_ipam=$(sed -n 's/^ *ipam_in_cluster *= *"\(v[0-9][^"]*\)"/\1/p' "$(dirname "$0")/../../management-cluster/versions.tf")
new_helm=$(sed -n 's/^ *helm_addon *= *"\(v[0-9][^"]*\)"/\1/p' "$(dirname "$0")/../../management-cluster/versions.tf")

# provider_at <provider name> <version>: whether every provider of that name, of any kind, has that
# version installed. Kubeadm's, rke2's and k3s's bootstrap and control-plane providers are two each.
provider_at() {
    kubectl get "${provider_kinds}" --all-namespaces -o json |
        jq -e --arg n "$1" --arg v "$2" '[.items[] | select(.metadata.name == $n)] | length > 0 and all(.[]; .status.installedVersion == $v)' > /dev/null
}

step "apply the older versions"
export TF_VAR_version_overrides="${old}" TF_VAR_provider_images="${old_images}" TF_VAR_provider_manifests="${old_manifests}"
apply_management_cluster
check_nodes
check_providers
vms_before=$(jq -c '.vm_ids | sort' "${work}/objects.json")
cluster_api=$(installed_version cluster-api)
[ "${cluster_api}" = v1.13.7 ] || fail "Cluster API is ${cluster_api}, not v1.13.7"
capmox=$(installed_version proxmox)
[ "${capmox}" = v0.9.0 ] || fail "capmox is ${capmox}, not v0.9.0"
provider_at rke2 v0.27.2 || fail 'rke2 is not at v0.27.2'
provider_at k3s v0.5.0 || fail 'k3s is not at v0.5.0'
provider_at in-cluster v1.1.0 || fail 'the in-cluster IPAM provider is not at v1.1.0'
provider_at helm v0.6.4 || fail 'the Add-on Provider for Helm is not at v0.6.4'
# No cluster uses a distribution, so Kubehenge's controller keeps its providers scaled to zero; the
# kubeadm ones move to the new Cluster API release below and must stay at zero through it.
classes="kubehenge-kubeadm kubehenge-rke2 kubehenge-k3s"
for class in ${classes}; do
    until_true 300 "${class}'s providers idle" providers_idle "${class}"
done

# record_versions: every 5 seconds, each provider's kind, name and installed version with the time, until
# versions.stop exists or the work directory is gone.
record_versions() {
    while [ -d "${work}" ] && [ ! -e "${work}/versions.stop" ]; do
        kubectl get "${provider_kinds}" --all-namespaces -o json 2> /dev/null |
            jq -r --arg t "$(date +%s)" '.items[] | [.kind, .metadata.name, (.status.installedVersion // ""), $t] | @tsv' || true
        sleep 5
    done
}

# upgraded_promptly <provider name>...: whether each provider of those names, of any kind, was seen at
# its version within 3 minutes of its manifests' ConfigMap being stored. An operator that misses the
# ConfigMap would otherwise wait for its backoff or resync, and the wait hook fail after 10 minutes.
upgraded_promptly() {
    for up_name in "$@"; do
        kubectl get "${provider_kinds}" --all-namespaces -o json |
            jq -r --arg n "${up_name}" '.items[] | select(.metadata.name == $n) | [.kind, .metadata.namespace, .metadata.name, .spec.version] | @tsv' |
            while IFS="$(printf '\t')" read -r up_kind up_ns up_n up_version; do
                up_stored=$(kubectl -n "${up_ns}" get configmap "$(printf '%s' "${up_kind}" | tr '[:upper:]' '[:lower:]')-${up_n}-${up_version}" \
                    -o jsonpath='{.metadata.creationTimestamp}') || fail "no manifests ConfigMap for ${up_kind} ${up_n} ${up_version}"
                up_seen=$(awk -F '\t' -v k="${up_kind}" -v n="${up_n}" -v v="${up_version}" '$1 == k && $2 == n && $3 == v { print $4; exit }' "${work}/versions.tsv")
                [ -n "${up_seen}" ] || fail "${up_kind} ${up_n} was never seen at ${up_version} during the upgrade"
                up_took=$((up_seen - $(date -d "${up_stored}" +%s)))
                echo "${up_kind} ${up_n} reached ${up_version} ${up_took}s after its manifests were stored"
                [ "${up_took}" -le 180 ] || fail "${up_kind} ${up_n} took ${up_took}s after its manifests to reach ${up_version}"
            done
    done
}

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
cluster_api=$(installed_version cluster-api)
[ "${cluster_api}" = "${new_cluster_api}" ] || fail "Cluster API is ${cluster_api}, not ${new_cluster_api}"
capmox=$(installed_version proxmox)
[ "${capmox}" = "${new_capmox}" ] || fail "capmox is ${capmox}, not ${new_capmox}"
upgraded_promptly cluster-api kubeadm proxmox rke2 k3s in-cluster helm
# The ones of distributions no cluster uses are scaled to zero, and upgrade all the same.
provider_at rke2 "${new_rke2}" || fail "rke2 is not at ${new_rke2}"
provider_at k3s "${new_k3s}" || fail "k3s is not at ${new_k3s}"
provider_at kubeadm "${new_cluster_api}" || fail "the kubeadm providers are not at ${new_cluster_api}"
provider_at in-cluster "${new_ipam}" || fail "the in-cluster IPAM provider is not at ${new_ipam}"
provider_at helm "${new_helm}" || fail "the Add-on Provider for Helm is not at ${new_helm}"
check_capmox_privileges

step destroy
destroy_and_check_nothing_left

printf '\nPASS\n'

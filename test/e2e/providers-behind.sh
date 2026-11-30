#!/bin/sh
# The Cluster API providers one released step behind the tested set, and the checks that a
# management cluster upgrades from them. Sourced by test/e2e/management-cluster-upgrade.sh, which
# holds them back with nothing in use, and by test/e2e/workload-cluster.sh through test/e2e/ci/run.sh,
# whose lanes of each distribution start their management cluster on them and upgrade it while their
# workload cluster runs. The versions and digests live here alone.
#
# The providers held back bring their images and their files' digests, as anyone holding one back
# must. Kubehenge's two Talos providers have no earlier release, so they stay at the tested set.
# Sourced after `set -eu`, with fail and until_true from common.sh.

provider_kinds=coreproviders,bootstrapproviders,controlplaneproviders,infrastructureproviders,ipamproviders,addonproviders

# shellcheck disable=SC2034 # read by the scripts that source this.
behind_versions='{"cluster_api":"v1.13.7","capmox":"v0.9.0","rke2":"v0.27.2","k3s":"v0.5.0","ipam_in_cluster":"v1.1.0","helm_addon":"v0.6.4"}'
# shellcheck disable=SC2034 # read by the scripts that source this.
behind_images='{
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
# shellcheck disable=SC2034 # read by the scripts that source this.
behind_manifests='{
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

# The providers' names, which are the names of their objects. A lane holds back all but capmox and the
# Add-on Provider for Helm: Kubehenge's builds of those two carry fixes that only apply on the tested
# release, and a lane that creates machines and add-ons needs them. The upgrade test holds all back.
# shellcheck disable=SC2034 # read by the scripts that source this.
behind_names_lane='cluster-api kubeadm rke2 k3s in-cluster'
# shellcheck disable=SC2034 # read by the scripts that source this.
behind_names_all='cluster-api kubeadm rke2 k3s in-cluster proxmox helm'

# providers_ready: whether every provider runs the version its spec names and is Ready. Not with
# kubectl wait, which cannot compare two fields of the object, the installed version with the spec's.
providers_ready() {
    kubectl get "${provider_kinds}" --all-namespaces -o json | jq -e '.items | length > 0 and all(.[];
        .status.installedVersion == .spec.version and any(.status.conditions[]?; .type == "Ready" and .status == "True"))' > /dev/null
}

# behind_lane: sets what a lane's management cluster is applied with, for the providers a lane holds
# back (behind_names_lane).
behind_lane() {
    TF_VAR_version_overrides=$(printf '%s' "${behind_versions}" | jq -c 'del(.capmox, .helm_addon)')
    TF_VAR_provider_images=$(printf '%s' "${behind_images}" | jq -c 'del(."InfrastructureProvider/proxmox", ."AddonProvider/helm")')
    TF_VAR_provider_manifests=$(printf '%s' "${behind_manifests}" | jq -c .)
    export TF_VAR_version_overrides TF_VAR_provider_images TF_VAR_provider_manifests
}

# provider_key <provider name>: its key in versions.tf and in behind_versions.
provider_key() {
    case $1 in
        cluster-api | kubeadm) echo cluster_api ;;
        in-cluster) echo ipam_in_cluster ;;
        proxmox) echo capmox ;;
        helm) echo helm_addon ;;
        *) echo "$1" ;;
    esac
}

# tested_version <key>: the version of the tested set.
tested_version() {
    sed -n "s/^ *$1 *= *\"\(v[0-9][^\"]*\)\"/\1/p" "$(dirname "$0")/../../management-cluster/versions.tf"
}

# provider_at <provider name> <version>: whether every provider of that name, of any kind, has that
# version installed. Kubeadm's, rke2's and k3s's bootstrap and control-plane providers are two each.
provider_at() {
    kubectl get "${provider_kinds}" --all-namespaces -o json |
        jq -e --arg n "$1" --arg v "$2" '[.items[] | select(.metadata.name == $n)] | length > 0 and all(.[]; .status.installedVersion == $v)' > /dev/null
}

# check_providers_behind <provider name>...: each is at its held-back version, as it was applied.
check_providers_behind() {
    for behind_name in "$@"; do
        behind_key=$(provider_key "${behind_name}")
        behind_want=$(printf '%s' "${behind_versions}" | jq -r --arg k "${behind_key}" '.[$k]')
        provider_at "${behind_name}" "${behind_want}" || fail "${behind_name} is not at ${behind_want}"
    done
}

# record_versions: every 5 seconds, each provider's kind, name and installed version with the time, until
# versions.stop exists or the work directory is gone.
record_versions() {
    # shellcheck disable=SC2154 # work is set by lib.sh, which sources this file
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
                up_cm="$(printf '%s' "${up_kind}" | tr '[:upper:]' '[:lower:]')-${up_n}-${up_version}"
                up_stored=$(kubectl -n "${up_ns}" get configmap "${up_cm}" -o jsonpath='{.metadata.creationTimestamp}') ||
                    fail "no manifests ConfigMap for ${up_kind} ${up_n} ${up_version}"
                up_seen=$(awk -F '\t' -v k="${up_kind}" -v n="${up_n}" -v v="${up_version}" '$1 == k && $2 == n && $3 == v { print $4; exit }' "${work}/versions.tsv")
                [ -n "${up_seen}" ] || fail "${up_kind} ${up_n} was never seen at ${up_version} during the upgrade"
                up_took=$((up_seen - $(date -d "${up_stored}" +%s)))
                echo "${up_kind} ${up_n} reached ${up_version} ${up_took}s after its manifests were stored"
                [ "${up_took}" -le 180 ] || fail "${up_kind} ${up_n} took ${up_took}s after its manifests to reach ${up_version}"
            done
    done
}

# check_providers_upgraded <provider name>...: each is at its version of the tested set, whether a
# cluster uses it or its Deployments are scaled to zero, and got there promptly.
check_providers_upgraded() {
    for up_provider in "$@"; do
        up_key=$(provider_key "${up_provider}")
        up_want=$(tested_version "${up_key}")
        provider_at "${up_provider}" "${up_want}" || fail "${up_provider} is not at ${up_want}"
    done
    upgraded_promptly "$@"
}

# upgrade_management_to_tested <directory>: applies the management cluster root configuration in
# <directory> at the tested set. The environment is the one its first apply ran in.
upgrade_management_to_tested() {
    export TF_VAR_version_overrides='{}' TF_VAR_provider_images='{}' TF_VAR_provider_manifests='{}'
    tofu -chdir="$1" init -input=false -lockfile=readonly > /dev/null
    tofu -chdir="$1" apply -input=false -auto-approve -no-color
}

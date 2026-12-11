#!/bin/sh
# Fetches what the integration tier runs against: envtest's kube-apiserver and etcd for this platform,
# and the CustomResourceDefinitions of Cluster API, of the Cluster API Operator and of the providers
# whose objects Kubehenge's charts and controllers write, from the releases the management cluster
# installs. Each download is checked
# against its SHA-256, and nothing is fetched again while the versions stay the same.
#   test/integration/assets.sh <directory>   ->  <directory>/bin, <directory>/crds
set -eu

dir=${1:?usage: $0 <directory>}
ENVTEST=v1.37.0
# Each file its own version and SHA-256, so that Renovate moves them together.
# renovate: datasource=github-release-attachments depName=kubernetes-sigs/cluster-api
CLUSTER_API=v1.15.0
CLUSTER_API_SHA256=fe6bc7720ec035bfd3ce5a3daa156e4a9a28a47721856ca6a190a6edadb30a5b
# renovate: datasource=github-release-attachments depName=kubernetes-sigs/cluster-api
CLUSTER_API_BOOTSTRAP=v1.15.0
CLUSTER_API_BOOTSTRAP_SHA256=6ff55d1c56f0f1fafdcfebbef129209adf52e345cd1c118740808c3215986bf4
# renovate: datasource=github-release-attachments depName=kubernetes-sigs/cluster-api
CLUSTER_API_CONTROL_PLANE=v1.15.0
CLUSTER_API_CONTROL_PLANE_SHA256=ec07568859e5a599213cef8108eb3967c3fb3613304a9b76d43936fdf8e10b6f
# renovate: datasource=github-release-attachments depName=ionos-cloud/cluster-api-provider-proxmox
CAPMOX=v0.9.2
CAPMOX_SHA256=6817322435b42cfda07a8f94006bacb709afb83445ce24545af253c7904755d8
# renovate: datasource=github-release-attachments depName=kubernetes-sigs/cluster-api-addon-provider-helm
HELM_ADDON=v0.6.6
HELM_ADDON_SHA256=d3d6d5e15074407f586066a8b0226b717fcaf7de4bf72ebe357ccb37b8482de5
# renovate: datasource=github-release-attachments depName=rancher/cluster-api-provider-rke2
RKE2_BOOTSTRAP=v0.27.4
RKE2_BOOTSTRAP_SHA256=813ab545174c8340afb89ee4dc99a89494771f57c2fca210bb03c95f13e7c6ae
# renovate: datasource=github-release-attachments depName=rancher/cluster-api-provider-rke2
RKE2_CONTROL_PLANE=v0.27.4
RKE2_CONTROL_PLANE_SHA256=e9886366036adc66a4ddb84b0b40724e256769d42de445e7359ad0bc4607abf7
# renovate: datasource=github-release-attachments depName=k3s-io/cluster-api-k3s
K3S_BOOTSTRAP=v0.5.1
K3S_BOOTSTRAP_SHA256=10dd7028c7ceb4a4e82ceba015a0720f1aec1801686aba3856220a7324e84aed
# renovate: datasource=github-release-attachments depName=k3s-io/cluster-api-k3s
K3S_CONTROL_PLANE=v0.5.1
K3S_CONTROL_PLANE_SHA256=0bc90f349c46f3c11f8451082d4433f8b71c0569eb21d4f1a7923725b09549e9
# renovate: datasource=github-release-attachments depName=kubehenge/cluster-api-bootstrap-provider-talos
TALOS_BOOTSTRAP=v0.7.0
TALOS_BOOTSTRAP_SHA256=0a46d57902fa63a9ad47d986f26596bd93c8a82b0ca6af8bc89753f9a65eabd8
# renovate: datasource=github-release-attachments depName=kubehenge/cluster-api-control-plane-provider-talos
TALOS_CONTROL_PLANE=v0.6.0
TALOS_CONTROL_PLANE_SHA256=806f88d687dd87862004aee1a557d8a7974df7bdb6bfb28f1f44e7ec7f1a2092
# renovate: datasource=github-release-attachments depName=cert-manager/cert-manager
CERT_MANAGER=v1.21.3
CERT_MANAGER_SHA256=29810b2a84c8ee0731a79679ee1dfd7e93cd750eb0244542eec47fa8700f2749
# renovate: datasource=github-release-attachments depName=kubernetes-sigs/cluster-api-operator
CAPI_OPERATOR=v0.30.1
CAPI_OPERATOR_SHA256=e1c91ebc22ced777c7f3be5c45bcaa8a04687e124b453c5b351f9f727ae1f63e

goos=$(go env GOOS)
goarch=$(go env GOARCH)
platform=${goos}-${goarch}
case "${platform}" in
    linux-amd64) envtest_sha256=f03faedfc68d2a78cee5cb02618bb44e7f67044f4c5fc957f72d3307fda61a9c ;;
    windows-amd64) envtest_sha256=755ad60aec5d99e4ea86363c2595b80144a4dceb5502de3b5c314cd923c29de9 ;;
    *)
        echo "integration-assets: no envtest checksum for ${platform}" >&2
        exit 1
        ;;
esac

stamp="${ENVTEST} ${platform} ${CLUSTER_API_SHA256} ${CLUSTER_API_BOOTSTRAP_SHA256} ${CLUSTER_API_CONTROL_PLANE_SHA256} ${CAPMOX_SHA256} ${HELM_ADDON_SHA256} ${RKE2_BOOTSTRAP_SHA256} ${RKE2_CONTROL_PLANE_SHA256} ${K3S_BOOTSTRAP_SHA256} ${K3S_CONTROL_PLANE_SHA256} ${TALOS_BOOTSTRAP_SHA256} ${TALOS_CONTROL_PLANE_SHA256} ${CERT_MANAGER_SHA256} ${CAPI_OPERATOR_SHA256}"
# No stamp yet means nothing is installed.
installed=$(cat "${dir}/versions" 2> /dev/null || true)
[ "${installed}" = "${stamp}" ] && exit 0

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
fetch() { # url sha256 destination
    "$(dirname "$0")/../../scripts/fetch.sh" "$1" "${work}/download" || {
        echo "integration-assets: could not download $1" >&2
        exit 1
    }
    echo "$2  ${work}/download" | sha256sum -c --quiet -
    mv "${work}/download" "$3"
}

rm -rf "${dir:?}/bin" "${dir:?}/crds"
mkdir -p "${dir}/bin" "${dir}/crds"
fetch "https://github.com/kubernetes-sigs/controller-tools/releases/download/envtest-${ENVTEST}/envtest-${ENVTEST}-${platform}.tar.gz" \
    "${envtest_sha256}" "${work}/envtest.tar.gz"
tar -xzf "${work}/envtest.tar.gz" -C "${work}"
cp "${work}"/controller-tools/envtest/* "${dir}/bin/"

# The components files hold more than CRDs; envtest installs only the CRDs among them.
gh=https://github.com
fetch "${gh}/kubernetes-sigs/cluster-api/releases/download/${CLUSTER_API}/core-components.yaml" \
    "${CLUSTER_API_SHA256}" "${dir}/crds/cluster-api.yaml"
fetch "${gh}/kubernetes-sigs/cluster-api/releases/download/${CLUSTER_API_BOOTSTRAP}/bootstrap-components.yaml" \
    "${CLUSTER_API_BOOTSTRAP_SHA256}" "${dir}/crds/kubeadm-bootstrap.yaml"
fetch "${gh}/kubernetes-sigs/cluster-api/releases/download/${CLUSTER_API_CONTROL_PLANE}/control-plane-components.yaml" \
    "${CLUSTER_API_CONTROL_PLANE_SHA256}" "${dir}/crds/kubeadm-control-plane.yaml"
fetch "${gh}/ionos-cloud/cluster-api-provider-proxmox/releases/download/${CAPMOX}/infrastructure-components.yaml" \
    "${CAPMOX_SHA256}" "${dir}/crds/proxmox.yaml"
fetch "${gh}/kubernetes-sigs/cluster-api-addon-provider-helm/releases/download/${HELM_ADDON}/addon-components.yaml" \
    "${HELM_ADDON_SHA256}" "${dir}/crds/helm-addon.yaml"
fetch "${gh}/rancher/cluster-api-provider-rke2/releases/download/${RKE2_BOOTSTRAP}/bootstrap-components.yaml" \
    "${RKE2_BOOTSTRAP_SHA256}" "${dir}/crds/rke2-bootstrap.yaml"
fetch "${gh}/rancher/cluster-api-provider-rke2/releases/download/${RKE2_CONTROL_PLANE}/control-plane-components.yaml" \
    "${RKE2_CONTROL_PLANE_SHA256}" "${dir}/crds/rke2-control-plane.yaml"
fetch "${gh}/k3s-io/cluster-api-k3s/releases/download/${K3S_BOOTSTRAP}/bootstrap-components.yaml" \
    "${K3S_BOOTSTRAP_SHA256}" "${dir}/crds/k3s-bootstrap.yaml"
fetch "${gh}/k3s-io/cluster-api-k3s/releases/download/${K3S_CONTROL_PLANE}/control-plane-components.yaml" \
    "${K3S_CONTROL_PLANE_SHA256}" "${dir}/crds/k3s-control-plane.yaml"
fetch "${gh}/kubehenge/cluster-api-bootstrap-provider-talos/releases/download/${TALOS_BOOTSTRAP}/bootstrap-components.yaml" \
    "${TALOS_BOOTSTRAP_SHA256}" "${dir}/crds/talos-bootstrap.yaml"
fetch "${gh}/kubehenge/cluster-api-control-plane-provider-talos/releases/download/${TALOS_CONTROL_PLANE}/control-plane-components.yaml" \
    "${TALOS_CONTROL_PLANE_SHA256}" "${dir}/crds/talos-control-plane.yaml"
fetch "${gh}/cert-manager/cert-manager/releases/download/${CERT_MANAGER}/cert-manager.crds.yaml" \
    "${CERT_MANAGER_SHA256}" "${dir}/crds/cert-manager.yaml"
fetch "${gh}/kubernetes-sigs/cluster-api-operator/releases/download/${CAPI_OPERATOR}/operator-components.yaml" \
    "${CAPI_OPERATOR_SHA256}" "${dir}/crds/cluster-api-operator.yaml"
echo "${stamp}" > "${dir}/versions"

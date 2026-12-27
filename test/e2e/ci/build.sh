#!/bin/sh
# Builds once, for every end-to-end lane of a run, what run.sh would otherwise build in each: the
# kubehenge binary, and the images of the controller, capmox, the Add-on Provider for Helm and the
# CSI plugin's controller in a registry's storage, which up.sh then serves from the lane's own
# registry under the same digests. The last three are checked against management-cluster/versions.tf
# as scripts/provider-image.sh always checks them.
#
#   test/e2e/ci/build.sh <out directory>
#
# Writes <out>/kubehenge, <out>/registry and <out>/controller-digest; run.sh uses them once they are
# in <work directory>/build.
set -eu

out=${1:?usage: $0 <out directory>}
script=$(readlink -f "$0")
here=$(dirname "${script}")
repo=$(readlink -f "${here}/../../..")
# The registry up.sh runs, pinned there.
REGISTRY_IMAGE=$(sed -n 's/^REGISTRY_IMAGE=//p' "${here}/up.sh")
[ -n "${REGISTRY_IMAGE}" ]
# shellcheck source=test/e2e/ci/pull-registry.sh
. "${here}/pull-registry.sh"
# shellcheck source=test/e2e/ci/templates.sh
. "${here}/templates.sh"
kubernetes_versions "${repo}"
pull_registry_image

mkdir -p "${out}/registry"
out=$(readlink -f "${out}")
docker run -d --name kubehenge-e2e-build-registry -p 127.0.0.1:5000:5000 \
    -v "${out}/registry:/var/lib/registry" -e OTEL_TRACES_EXPORTER=none "${REGISTRY_IMAGE}" > /dev/null
trap 'docker rm -f kubehenge-e2e-build-registry > /dev/null' EXIT
registry=127.0.0.1:5000

# The providers' builds spend most of their time fetching their source and Go toolchain, so they run
# beside the controller's.
make -s -C "${repo}" capmox-image CAPMOX_IMAGE="${registry}/kubehenge/cluster-api-provider-proxmox" \
    KO_FLAGS=--insecure-registry > "${out}/capmox.log" 2>&1 &
capmox=$!
make -s -C "${repo}" helm-addon-image HELM_ADDON_IMAGE="${registry}/kubehenge/cluster-api-addon-provider-helm" \
    KO_FLAGS=--insecure-registry > "${out}/helm-addon.log" 2>&1 &
helm_addon=$!
make -s -C "${repo}" proxmox-csi-image PROXMOX_CSI_IMAGE="${registry}/kubehenge/proxmox-csi-controller" \
    KO_FLAGS=--insecure-registry > "${out}/proxmox-csi.log" 2>&1 &
proxmox_csi=$!
# Both builds leave out the pin of the k3s release the lanes upgrade to, so that a lane proves an
# upgrade to a release Kubehenge does not ship.
pins=${repo}/pkg/provisioner/releasepins.txt
unshipped=$(grep "^${to%.*}\.[0-9]*+k3s" "${pins}" | sort -V | tail -n 1)
[ -n "${unshipped}" ]
grep -vxF "${unshipped}" "${pins}" > "${out}/releasepins.txt"
printf '{"Replace":{"%s":"%s"}}\n' "${pins}" "${out}/releasepins.txt" > "${out}/overlay.json"
export GOFLAGS="${GOFLAGS:-} -overlay=${out}/overlay.json"
make -s -C "${repo}" build
if grep -qaF "${unshipped}" "${repo}/dist/kubehenge"; then
    echo "the build still pins ${unshipped%% *}" >&2
    exit 1
fi
cp "${repo}/dist/kubehenge" "${out}/kubehenge"
digest=$(make -s -C "${repo}" image IMAGE="${registry}/kubehenge/kubehenge" KO_FLAGS=--insecure-registry |
    sed -n 's/.*@//p')
case "${digest}" in
    sha256:*) ;;
    *)
        echo "the controller image was not pushed" >&2
        exit 1
        ;;
esac
for provider in capmox helm-addon proxmox-csi; do
    case "${provider}" in
        capmox) pid=${capmox} ;;
        helm-addon) pid=${helm_addon} ;;
        *) pid=${proxmox_csi} ;;
    esac
    # shellcheck disable=SC2310 # the status is reported here, with the build's log.
    if ! wait "${pid}"; then
        cat "${out}/${provider}.log" >&2
        echo "the ${provider} image was not built" >&2
        exit 1
    fi
    tail -n 1 "${out}/${provider}.log"
    rm "${out}/${provider}.log"
done
printf '%s\n' "${digest}" > "${out}/controller-digest"
echo "built kubehenge and the controller's image ${digest}"

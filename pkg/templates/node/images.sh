#!/bin/sh
# Pulls the control-plane images of a Kubernetes version into a kubeadm template as it is baked,
# keeping each only once Kubernetes' release signature for the digest pulled checks out, and has
# containerd run kubeadm's pause image rather than pulling its own by tag on a node's first pod:
#
#   kubehenge-images <Kubernetes version> [medium]
#
# With `medium` the images are the bake's medium's instead, which its runner downloaded and checked
# against the digests of the release's registry. This only imports them into containerd, and refuses
# a node whose kubeadm wants an image the medium lacks, as a pull would find out on the first boot.
set -eu

version=$1
if [ "${2:-}" = medium ]; then
    medium=/run/medium
    mkdir -p "${medium}"
    mountpoint -q "${medium}" || mount -o ro,context=system_u:object_r:container_file_t:s0 -L kubemedium "${medium}"
    trap 'umount "${medium}"' EXIT
    for archive in "${medium}"/images/*.tar; do
        ctr --namespace k8s.io images import "${archive}" > /dev/null
    done
    images=$(kubeadm config images list --kubernetes-version "${version}")
    for image in ${images}; do
        crictl inspecti "${image}" > /dev/null || {
            echo "kubehenge-images: the medium holds no ${image}" >&2
            exit 1
        }
    done
    pause=$(printf '%s\n' "${images}" | grep -m 1 /pause:)
    sed -i "s#registry.k8s.io/pause:[^\"']*#${pause}#" /etc/containerd/config.toml
    systemctl restart containerd
    exit 0
fi
# Not v3.1.6: it verifies only signatures of cosign's own predicate type, so it refuses the ones
# Kubernetes' release signs its images with.
# renovate: datasource=github-release-attachments depName=sigstore/cosign
COSIGN=v3.1.6
COSIGN_SHA256=318a99ade4156a0c4113aa983b46c0a0830fa7896a096c63121ee47b610a94c6

work=$(mktemp -d -p /var/tmp)
trap 'rm -rf "${work}"' EXIT
# GitHub's release download address can answer 504 for hours while its API serves the same file.
# The API's limit without a token is 60 requests an hour per address, which is why it comes second.
curl --fail --silent --show-error --location --proto '=https' --retry 2 --retry-all-errors \
    --output "${work}/cosign" "https://github.com/sigstore/cosign/releases/download/${COSIGN}/cosign-linux-amd64" || {
    api=https://api.github.com/repos/sigstore/cosign/releases
    curl --fail --silent --show-error --location --proto '=https' --retry 8 --retry-all-errors \
        --output "${work}/release.json" "${api}/tags/${COSIGN}"
    # The pretty-printed answer lists each asset's "url" before its "name".
    id=$(awk '
        /releases\/assets\/[0-9]+"/ { id = $0; sub(/.*releases\/assets\//, "", id); sub(/".*/, "", id) }
        $1 == "\"name\":" && $2 == "\"cosign-linux-amd64\"," { print id; exit }' "${work}/release.json")
    [ -n "${id}" ] || {
        echo "kubehenge-images: cosign ${COSIGN} has no asset cosign-linux-amd64" >&2
        exit 1
    }
    curl --fail --silent --show-error --location --proto '=https' --retry 8 --retry-all-errors \
        --header 'Accept: application/octet-stream' --output "${work}/cosign" "${api}/assets/${id}"
}
echo "${COSIGN_SHA256}  ${work}/cosign" | sha256sum --check --strict --quiet
chmod 0755 "${work}/cosign"

# Sigstore's trusted root is fetched once, before any pull, and every verify reads it from disk. A
# dropped connection to Sigstore is then never read as a missing signature and never costs a pulled
# image.
trusted_root=${work}/trusted_root.json
HOME="${work}" PATH="${work}:${PATH}" "$(dirname "$0")/sigstore-root.sh" "${trusted_root}" || {
    echo "kubehenge-images: could not fetch Sigstore's trusted root" >&2
    exit 1
}

images=$(kubeadm config images list --kubernetes-version "${version}")
for image in ${images}; do
    crictl pull "${image}" > /dev/null
    pulled=$(crictl inspecti --output go-template --template '{{range .status.repoDigests}}{{println .}}{{end}}' "${image}" | grep -m 1 -F "${image%:*}@sha256:")
    # The release's signature is the image's .sig tag. cosign reads only the OCI referrers once it
    # finds one, and newer images carry a verification summary there, signed by another account.
    HOME="${work}" "${work}/cosign" verify --new-bundle-format=false --trusted-root "${trusted_root}" --certificate-identity krel-trust@k8s-releng-prod.iam.gserviceaccount.com \
        --certificate-oidc-issuer https://accounts.google.com "${pulled}" > /dev/null || {
        crictl rmi "${image}" > /dev/null
        echo "kubehenge-images: ${pulled} has no signature of Kubernetes' release" >&2
        exit 1
    }
done

pause=$(printf '%s\n' "${images}" | grep -m 1 /pause:)
sed -i "s#registry.k8s.io/pause:[^\"']*#${pause}#" /etc/containerd/config.toml
systemctl restart containerd

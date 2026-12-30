#!/bin/sh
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
# Not v3.1.6: it refuses the signatures Kubernetes' release signs its images with.
# renovate: datasource=github-release-attachments depName=sigstore/cosign
COSIGN=v3.1.7
COSIGN_SHA256=51c91de4d1a42872db0067b48518175e8cb08f6c1d53c21bdc8cb1c552f53afe

work=$(mktemp -d -p /var/tmp)
trap 'rm -rf "${work}"' EXIT
curl --fail --silent --show-error --location --proto '=https' --retry 2 --retry-all-errors \
    --output "${work}/cosign" "https://github.com/sigstore/cosign/releases/download/${COSIGN}/cosign-linux-amd64" || {
    api=https://api.github.com/repos/sigstore/cosign/releases
    curl --fail --silent --show-error --location --proto '=https' --retry 8 --retry-all-errors \
        --output "${work}/release.json" "${api}/tags/${COSIGN}"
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

# It is fetched first, for the newest keys, and the shipped one serves a site that cannot reach
# Sigstore.
trusted_root=${work}/trusted_root.json
shipped=
SIGSTORE_ATTEMPTS=2 SIGSTORE_LIMIT=20 HOME="${work}" PATH="${work}:${PATH}" "$(dirname "$0")/sigstore-root.sh" "${trusted_root}" || {
    echo "kubehenge-images: using the trusted root this version of Kubehenge ships" >&2
    cp "$(dirname "$0")/sigstore-trusted-root.json" "${trusted_root}"
    shipped=", checked with the trusted root Kubehenge ships, as Sigstore's could not be fetched"
}

attempts=5
network='dial tcp|i/o timeout|connection refused|connection reset|no such host|network is unreachable|TLS handshake timeout|Client\.Timeout|unexpected EOF|: EOF$|proxyconnect|(http|unexpected) status code:? (429|5[0-9][0-9])|TOOMANYREQUESTS'

images=$(kubeadm config images list --kubernetes-version "${version}")
for image in ${images}; do
    attempt=1
    until crictl pull "${image}" > /dev/null; do
        echo "kubehenge-images: pulling ${image} failed, attempt ${attempt} of ${attempts}" >&2
        [ "${attempt}" -lt "${attempts}" ] || exit 1
        sleep $((attempt * 5))
        attempt=$((attempt + 1))
    done
    pulled=$(crictl inspecti --output go-template --template '{{range .status.repoDigests}}{{println .}}{{end}}' "${image}" | grep -m 1 -F "${image%:*}@sha256:")
    # The release's signature is the image's .sig tag. cosign reads only the OCI referrers once it
    # finds one, and newer images carry a verification summary there, signed by another account.
    attempt=1
    until HOME="${work}" "${work}/cosign" verify --new-bundle-format=false --trusted-root "${trusted_root}" --certificate-identity krel-trust@k8s-releng-prod.iam.gserviceaccount.com \
        --certificate-oidc-issuer https://accounts.google.com "${pulled}" > /dev/null 2> "${work}/verify.log"; do
        cat "${work}/verify.log" >&2
        if grep -q -E "${network}" "${work}/verify.log" && [ "${attempt}" -lt "${attempts}" ]; then
            echo "kubehenge-images: verifying ${pulled} failed, attempt ${attempt} of ${attempts}" >&2
            sleep $((attempt * 5))
            attempt=$((attempt + 1))
            continue
        fi
        crictl rmi "${image}" > /dev/null
        echo "kubehenge-images: ${pulled} has no signature of Kubernetes' release (attempt ${attempt} of ${attempts})${shipped}" >&2
        exit 1
    done
done

pause=$(printf '%s\n' "${images}" | grep -m 1 /pause:)
sed -i "s#registry.k8s.io/pause:[^\"']*#${pause}#" /etc/containerd/config.toml
systemctl restart containerd

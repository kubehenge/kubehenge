#!/bin/sh
set -eu

# shellcheck source=common.sh
. "$(dirname "$0")/common.sh"
# shellcheck source=services-common.sh
. "$(dirname "$0")/services-common.sh"

upload() {
    location=$(reg -K "${work}/push" -X POST -D - -o /dev/null "https://${registry}/v2/local/e2e/blobs/uploads/" |
        tr -d '\r' | awk 'tolower($1) == "location:" { print $2 }')
    case ${location} in
        /*) location="https://${registry}${location}" ;;
        *) ;;
    esac
    digest=sha256:$(sha256sum "$1" | cut -d ' ' -f 1)
    reg -K "${work}/push" -X PUT -H "Content-Type: application/octet-stream" --data-binary "@$1" -o /dev/null "${location}?digest=${digest}"
}
described() { jq -cn --arg t "$1" --arg d "sha256:$(sha256sum "$2" | cut -d ' ' -f 1)" --argjson s "$(wc -c < "$2")" '{mediaType: $t, digest: $d, size: $s}'; }

services_host='      - name: servicesHost
        value: {registry: {enabled: true, sizeGiB: 10}}'

step "a one-node Talos services cluster with its registry"
kubectl create namespace "${ns}"
manifest services "${KUBEHENGE_E2E_ENDPOINT}" "${KUBEHENGE_E2E_ADDRESSES}" 3 5120 "${services_host}" > "${work}/services.yaml"
services_up
served=$(record addresses)
[ "${served}" = "${KUBEHENGE_E2E_ENDPOINT}" ] || fail "the services are at ${served}, not the API address"

step "a second services cluster is refused"
manifest other "${KUBEHENGE_E2E_ENDPOINT}" "${KUBEHENGE_E2E_ADDRESSES}" 3 5120 "${services_host}" > "${work}/other.yaml"
if refused=$(kubectl apply --dry-run=server -f "${work}/other.yaml" 2>&1); then
    fail "a second services cluster was accepted"
fi
case ${refused} in
    *"there is only one"*) ;;
    *) fail "the second services cluster was refused for another reason: ${refused}" ;;
esac

step "pushing takes the password, pulling takes none"
kubectl -n kubehenge-system get secret kubehenge-services -o jsonpath='{.data.password}' | base64 -d |
    sed 's/.*/user = "push:&"/' > "${work}/push"
code=$(curl -sS --cacert "${work}/ca.crt" -o /dev/null -w '%{http_code}' -X POST "https://${registry}/v2/local/e2e/blobs/uploads/")
[ "${code}" = 401 ] || fail "a push without a password was answered ${code}"
printf '{}' > "${work}/config"
head -c 1048576 /dev/urandom > "${work}/layer"
upload "${work}/config"
upload "${work}/layer"
jq -cn --argjson c "$(described application/vnd.oci.empty.v1+json "${work}/config")" \
    --argjson l "$(described application/vnd.oci.image.layer.v1.tar "${work}/layer")" \
    '{schemaVersion: 2, mediaType: "application/vnd.oci.image.manifest.v1+json", artifactType: "application/vnd.kubehenge.e2e", config: $c, layers: [$l]}' > "${work}/manifest"
reg -K "${work}/push" -X PUT -H "Content-Type: application/vnd.oci.image.manifest.v1+json" --data-binary "@${work}/manifest" -o /dev/null "https://${registry}/v2/local/e2e/manifests/v1"
reg -H "Accept: application/vnd.oci.image.manifest.v1+json" -o "${work}/pulled" "https://${registry}/v2/local/e2e/manifests/v1"
cmp "${work}/pulled" "${work}/manifest"
layer=$(sha256sum "${work}/layer" | cut -d ' ' -f 1)
reg -o "${work}/pulled" "https://${registry}/v2/local/e2e/blobs/sha256:${layer}"
cmp "${work}/pulled" "${work}/layer"

step "a public image through the cache"
reg -H "Accept: application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json" -o /dev/null \
    "https://${registry}/v2/registry.k8s.io/pause/manifests/3.10"

step "deleted and made again, the services come up with the same address and CA"
cp "${work}/ca.crt" "${work}/first-ca.crt"
services_down
record cluster > /dev/null
services_up
cmp "${work}/first-ca.crt" "${work}/ca.crt" || fail "the services came up with another CA"
reg -o /dev/null "https://${registry}/v2/"

step "delete, then remove the address and CA"
services_down
kubectl -n kubehenge-system delete configmap/kubehenge-services secret/kubehenge-services
kubectl delete namespace "${ns}" --wait --timeout=5m

printf '\nPASS\n'

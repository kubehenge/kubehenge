#!/bin/sh
set -eu

: "${KUBECONFIG:?KUBECONFIG must point at the management cluster}"
: "${KUBEHENGE_E2E_BRIDGE:?}" "${KUBEHENGE_E2E_PREFIX:?}" "${KUBEHENGE_E2E_GATEWAY:?}" "${KUBEHENGE_E2E_DNS:?}" "${KUBEHENGE_E2E_STORAGE:?}"
: "${KUBEHENGE_E2E_ADDRESSES:?}" "${KUBEHENGE_E2E_ENDPOINT:?}" "${KUBEHENGE_E2E_VERSION:?}" "${KUBEHENGE_E2E_TALOS_VERSION:?}"
: "${KUBEHENGE_E2E_CLIENT_ADDRESSES:?}" "${KUBEHENGE_E2E_CLIENT_ENDPOINT:?}"

# shellcheck source=common.sh
. "$(dirname "$0")/common.sh"

work=$(mktemp -d)
ns=e2e-services-$(head -c 4 /dev/urandom | od -An -tx1 | tr -d ' \n')
cleanup() {
    status=$?
    if [ "${status}" -ne 0 ]; then
        printf '\nleaving the cluster in %s for inspection; delete it with: kubectl -n %s annotate clusters --all kubehenge.dev/allow-deletion=true && kubectl delete namespace %s\n' "${ns}" "${ns}" "${ns}"
    fi
    rm -rf "${work}"
}
trap cleanup EXIT

json_list() { printf '%s' "$1" | jq -R 'split(",")'; }
registry="${KUBEHENGE_E2E_ENDPOINT}:32380"
reg() { curl -sS --fail --cacert "${work}/ca.crt" --retry 12 --retry-all-errors --retry-delay 5 --max-time 120 "$@"; }
host_variables='      - name: servicesHost
        value: {registry: {enabled: true, sizeGiB: 10}, metrics: true, logs: true}'
record() { kubectl -n kubehenge-system get configmap kubehenge-services -o jsonpath="{.data.$1}"; }

# The name, the API address, the node addresses, the memory in MiB and the variables of its own.
manifest() {
    cat << EOF
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: $1
  namespace: ${ns}
spec:
  topology:
    classRef:
      name: kubehenge-talos
      namespace: kubehenge-system
    version: ${KUBEHENGE_E2E_VERSION}
    controlPlane:
      replicas: 1
    workers:
      machineDeployments:
        - class: worker
          name: md-0
          replicas: 0
    variables:
${own_registry}
      - name: talosVersion
        value: ${KUBEHENGE_E2E_TALOS_VERSION}
      - name: controlPlaneEndpoint
        value: $2
      - name: network
        value:
          bridge: ${KUBEHENGE_E2E_BRIDGE}
          addresses: $(json_list "$3")
          prefix: ${KUBEHENGE_E2E_PREFIX}
          gateway: ${KUBEHENGE_E2E_GATEWAY}
          dnsServers: $(json_list "${KUBEHENGE_E2E_DNS}")
      - name: storage
        value: ${KUBEHENGE_E2E_STORAGE}
      - name: controlPlaneMachine
        value: {cores: 4, memoryMiB: $4}
      - name: monitoring
        value: {enabled: true}
      - name: logs
        value: {enabled: true, sizeGiB: 5}
$5
EOF
}

services_up() {
    webhook_retried kubectl apply -f "${work}/services.yaml"
    kubectl -n "${ns}" wait --for=condition=ServicesReady cluster/services --timeout=45m
    record ca\.crt > "${work}/ca.crt"
}
services_down() {
    webhook_retried kubectl -n "${ns}" annotate cluster/services kubehenge.dev/allow-deletion=true > /dev/null
    said=$(kubectl -n "${ns}" delete cluster/services --dry-run=server 2>&1)
    case ${said} in
        *"images are deleted with it"*) ;;
        *) fail "deleting the services cluster did not say what is lost: ${said}" ;;
    esac
    webhook_retried kubectl -n "${ns}" delete cluster/services --wait --timeout=30m
}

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

step "a one-node Talos services cluster with its registry"
kubectl create namespace "${ns}"
manifest services "${KUBEHENGE_E2E_ENDPOINT}" "${KUBEHENGE_E2E_ADDRESSES}" 8192 "${host_variables}" > "${work}/services.yaml"
services_up
served=$(record addresses)
[ "${served}" = "${KUBEHENGE_E2E_ENDPOINT}" ] || fail "the services are at ${served}, not the API address"

step "a second services cluster is refused"
manifest other "${KUBEHENGE_E2E_ENDPOINT}" "${KUBEHENGE_E2E_ADDRESSES}" 8192 "${host_variables}" > "${work}/other.yaml"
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

step "another cluster sends its metrics and logs under its own name"
kubeconfig() { kubectl -n "${ns}" get secret "$1-kubeconfig" -o jsonpath='{.data.value}' | base64 -d > "${work}/$1"; }
# The working sets of the services cluster's Prometheus and Loki, in MiB.
central_memory() {
    node=$(KUBECONFIG="${work}/services" kubectl get nodes -o jsonpath='{.items[0].metadata.name}')
    KUBECONFIG="${work}/services" kubectl get --raw "/api/v1/nodes/${node}/proxy/stats/summary" |
        jq '[.pods[] | select(.podRef.name | startswith("prometheus-") or . == "loki-0") | .memory.workingSetBytes] | add / 1048576 | floor'
}
kubeconfig services
before=$(central_memory)
manifest client "${KUBEHENGE_E2E_CLIENT_ENDPOINT}" "${KUBEHENGE_E2E_CLIENT_ADDRESSES}" 6144 "" > "${work}/client.yaml"
webhook_retried kubectl apply -f "${work}/client.yaml"
kubectl -n "${ns}" wait --for=condition=ServicesConnected cluster/client --timeout=45m
kubectl -n "${ns}" wait --for=condition=Available cluster/client --timeout=45m
metrics_arrive() {
    seen=$(KUBECONFIG="${work}/services" kubectl get --raw \
        "/api/v1/namespaces/monitoring/services/http:kube-prometheus-stack-prometheus:9090/proxy/api/v1/query?query=count(up%7Bcluster%3D%22${ns}.client%22%7D)" 2>&1)
    printf '%s' "${seen}" | jq -e '.data.result | length > 0' > /dev/null 2>&1
}
until_true 900 "the client's metrics at the services cluster" metrics_arrive
KUBECONFIG="${work}/services" kubectl -n logging port-forward statefulset/loki :3100 > "${work}/forward" 2>&1 &
forward=$!
await_forward "${work}/forward" "${forward}"
logs_arrive() {
    seen=$(curl -sS "http://127.0.0.1:${forward_port}/loki/api/v1/label/cluster/values" 2>&1)
    printf '%s' "${seen}" | jq -e --arg c "${ns}.client" '.data | index($c)' > /dev/null 2>&1
}
until_true 900 "the client's logs at the services cluster" logs_arrive
kill "${forward}"
after=$(central_memory)
printf 'central Prometheus and Loki: %s MiB alone, %s MiB with one sender, about %s MiB with five\n' \
    "${before}" "${after}" $((before + 5 * (after - before)))
webhook_retried kubectl -n "${ns}" annotate cluster/client kubehenge.dev/allow-deletion=true > /dev/null
webhook_retried kubectl -n "${ns}" delete cluster/client --wait --timeout=30m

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

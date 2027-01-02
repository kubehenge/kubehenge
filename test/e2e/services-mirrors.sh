#!/bin/sh
set -eu

# shellcheck source=common.sh
. "$(dirname "$0")/common.sh"
# shellcheck source=services-common.sh
. "$(dirname "$0")/services-common.sh"
: "${KUBEHENGE_E2E_CLIENT_ADDRESSES:?}" "${KUBEHENGE_E2E_CLIENT_ENDPOINT:?}"

client() { kubectl --kubeconfig "${work}/client.kubeconfig" "$@"; }
# Pulls an image the client's node does not hold yet.
client_pulls() {
    client -n kube-system run "pause-$1" --image="registry.k8s.io/pause:$1" --restart=Never \
        --overrides='{"spec":{"hostNetwork":true,"tolerations":[{"operator":"Exists"}]}}'
    client -n kube-system wait --for=condition=Ready "pod/pause-$1" --timeout=5m
}

step "a one-node Talos services cluster with its registry"
kubectl create namespace "${ns}"
manifest services "${KUBEHENGE_E2E_ENDPOINT}" "${KUBEHENGE_E2E_ADDRESSES}" 3 5120 '      - name: servicesHost
        value: {registry: {enabled: true, sizeGiB: 10}}' > "${work}/services.yaml"
services_up

step "another cluster pulls through the registry"
manifest client "${KUBEHENGE_E2E_CLIENT_ENDPOINT}" "${KUBEHENGE_E2E_CLIENT_ADDRESSES}" 2 4096 '      - name: sharedServices
        value: {registry: true}' > "${work}/client.yaml"
webhook_retried kubectl apply -f "${work}/client.yaml"
kubectl -n "${ns}" wait --for=condition=ServicesConnected cluster/client --timeout=45m
kubeconfig_of client
client wait --for=condition=Ready nodes --all --timeout=10m
client_pulls 3.9
reg -o "${work}/tags" "https://${registry}/v2/registry.k8s.io/pause/tags/list"
jq -e '.tags | index("3.9")' "${work}/tags" > /dev/null || fail "the other cluster pulled around the registry: $(cat "${work}/tags")"

step "with the services gone, the cluster pulls from the real registry and can be deleted"
services_down
client_pulls 3.8
webhook_retried kubectl -n "${ns}" annotate cluster/client kubehenge.dev/allow-deletion=true > /dev/null
webhook_retried kubectl -n "${ns}" delete cluster/client --wait --timeout=30m

step "remove the address and CA"
kubectl -n kubehenge-system delete configmap/kubehenge-services secret/kubehenge-services
kubectl delete namespace "${ns}" --wait --timeout=5m

printf '\nPASS\n'

#!/bin/sh

: "${KUBECONFIG:?KUBECONFIG must point at the management cluster}"
: "${KUBEHENGE_E2E_BRIDGE:?}" "${KUBEHENGE_E2E_PREFIX:?}" "${KUBEHENGE_E2E_GATEWAY:?}" "${KUBEHENGE_E2E_DNS:?}" "${KUBEHENGE_E2E_STORAGE:?}"
: "${KUBEHENGE_E2E_ADDRESSES:?}" "${KUBEHENGE_E2E_ENDPOINT:?}" "${KUBEHENGE_E2E_VERSION:?}" "${KUBEHENGE_E2E_TALOS_VERSION:?}"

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
# shellcheck disable=SC2034 # the lane scripts use it.
registry="${KUBEHENGE_E2E_ENDPOINT}:32380"
reg() { curl -sS --fail --cacert "${work}/ca.crt" --retry 12 --retry-all-errors --retry-delay 5 --max-time 120 "$@"; }
kubeconfig_of() { kubectl -n "${ns}" get secret "$1-kubeconfig" -o jsonpath='{.data.value}' | base64 -d > "${work}/$1.kubeconfig"; }
record() { kubectl -n kubehenge-system get configmap kubehenge-services -o jsonpath="{.data.$1}"; }

# shellcheck disable=SC2154 # common.sh sets own_registry.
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
        value: {cores: $4, memoryMiB: $5}
$6
EOF
}

services_up() {
    webhook_retried kubectl apply -f "${work}/services.yaml"
    kubectl -n "${ns}" wait --for=condition=ServicesReady cluster/services --timeout=45m
    record 'ca\.crt' > "${work}/ca.crt"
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

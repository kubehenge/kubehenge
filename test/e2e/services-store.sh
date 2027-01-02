#!/bin/sh
set -eu

: "${KUBEHENGE_E2E_CLIENT_ENDPOINT:?}" "${KUBEHENGE_E2E_CLIENT_ADDRESSES:?}"

# shellcheck source=common.sh
. "$(dirname "$0")/common.sh"
# shellcheck source=services-common.sh
. "$(dirname "$0")/services-common.sh"

store="https://${KUBEHENGE_E2E_ENDPOINT}:32381/backups"
# The status curl's answer has, signed with the store key of the cluster "client".
stored() { curl -sS --cacert "${work}/ca.crt" -K "${work}/s3" --aws-sigv4 aws:amz:us-east-1:s3 --max-time 120 -w '%{http_code}' "$@"; }
own_key_writes() {
    [ "$(stored -o /dev/null -X PUT --data-binary "@${work}/object" "${store}/${ns}.client/probe")" = 200 ]
}
store_keeps_folders() {
    until_true 600 "the store takes the key of the cluster client" own_key_writes
    stored -o "${work}/pulled" "${store}/${ns}.client/probe" > /dev/null
    cmp "${work}/pulled" "${work}/object"
    code=$(stored -o /dev/null -X PUT --data-binary "@${work}/object" "${store}/${ns}.other/probe")
    [ "${code}" = 403 ] || fail "writing another cluster's folder was answered ${code}"
    code=$(stored -o /dev/null "${store}?list-type=2")
    [ "${code}" = 403 ] || fail "listing the whole bucket was answered ${code}"
}

step "a one-node Talos services cluster with its backup store"
kubectl create namespace "${ns}"
manifest services "${KUBEHENGE_E2E_ENDPOINT}" "${KUBEHENGE_E2E_ADDRESSES}" 3 6144 '      - name: servicesHost
        value: {registry: {enabled: true, sizeGiB: 10}, backups: {enabled: true, sizeGiB: 10}}' > "${work}/services.yaml"
services_up

step "a cluster's key of the backup store reaches its own folder only"
# Paused, so no VM is made: only its key in the store is used.
manifest client "${KUBEHENGE_E2E_CLIENT_ENDPOINT}" "${KUBEHENGE_E2E_CLIENT_ADDRESSES}" 4 8192 '      - name: backups
        value: {enabled: true, target: services, secondTarget: ""}' |
    awk '{ print } /^spec:$/ { print "  paused: true" }' > "${work}/client.yaml"
webhook_retried kubectl apply -f "${work}/client.yaml"
until_true 300 "the controller makes the client's key" kubectl -n "${ns}" get secret client.services-store
for part in accessKeyID secretAccessKey; do
    kubectl -n "${ns}" get secret client.services-store -o "jsonpath={.data.${part}}" | base64 -d > "${work}/${part}"
done
printf 'user = "%s:%s"\n' "$(cat "${work}/accessKeyID")" "$(cat "${work}/secretAccessKey")" > "${work}/s3"
date > "${work}/object"
store_keeps_folders

step "a store made again takes the key the cluster holds"
services_down
services_up
store_keeps_folders

step "delete, then remove the address and CA"
webhook_retried kubectl -n "${ns}" annotate cluster/client kubehenge.dev/allow-deletion=true > /dev/null
webhook_retried kubectl -n "${ns}" delete cluster/client --wait=false
# Cluster API leaves a paused cluster it has seen before in its deletion, and has already let go of any other.
kubectl -n "${ns}" patch cluster/client --type=merge -p '{"spec":{"paused":false}}' 2> /dev/null || :
kubectl -n "${ns}" wait --for=delete cluster/client --timeout=5m
services_down
kubectl -n kubehenge-system delete configmap/kubehenge-services secret/kubehenge-services secret/kubehenge-services-store-admin
kubectl delete namespace "${ns}" --wait --timeout=5m

printf '\nPASS\n'

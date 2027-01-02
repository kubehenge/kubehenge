#!/bin/sh
set -eu

: "${KUBEHENGE_E2E_CLIENT_ENDPOINT:?}" "${KUBEHENGE_E2E_CLIENT_ADDRESSES:?}"

# shellcheck source=common.sh
. "$(dirname "$0")/common.sh"
# shellcheck source=services-common.sh
. "$(dirname "$0")/services-common.sh"

client() { kubectl --kubeconfig "${work}/client.kubeconfig" "$@"; }
found() {
    kubectl -n "${ns}" get cluster/client -o jsonpath='{.status.conditions[?(@.type=="Vulnerabilities")].message}'
}
server() { client -n trivy-system get configmap trivy-operator-trivy-config -o jsonpath='{.data.trivy\.serverURL}'; }
scans_shared() { case $(server) in *":32384") ;; *) return 1 ;; esac }
scans_alone() { case $(server) in *"trivy-service"*) ;; *) return 1 ;; esac }
reported() { [ -n "$(client -n "$1" get vulnerabilityreports -o name 2> /dev/null)" ]; }
# An image old enough to have critical vulnerabilities with a fix.
old_workload() {
    client create namespace "$1"
    client -n "$1" create deployment old --image="$2"
}
nginx=mirror.gcr.io/library/nginx:1.20.0@sha256:ea4560b87ff03479670d15df426f7d02e30cb6340dcd3004cdfc048d6a1d54b4
redis=mirror.gcr.io/library/redis:6.0.0@sha256:9c2d321d367c582fc103ad36b7326a0edd5b558e0c987d0bea3b58bac008b20f

step "a cluster scans on its own, without a services cluster"
kubectl create namespace "${ns}"
manifest client "${KUBEHENGE_E2E_CLIENT_ENDPOINT}" "${KUBEHENGE_E2E_CLIENT_ADDRESSES}" 3 5120 '      - name: scanning
        value: {enabled: true}' > "${work}/client.yaml"
webhook_retried kubectl apply -f "${work}/client.yaml"
kubectl -n "${ns}" wait --for=condition=Vulnerabilities cluster/client --timeout=45m
kubeconfig_of client
old_workload old "${nginx}"
until_true 900 "a report on the old image" reported old
named() { case $(found) in *"old ("*" critical"*) ;; *) return 1 ;; esac }
until_true 600 "the cluster's findings name the namespace" named
found

step "a cluster with its memory full is left alone"
running_pods() {
    client get pods -A -o json | jq -r '.items[] | select(.metadata.namespace != "trivy-system" and .status.phase == "Running")
        | "\(.metadata.namespace)/\(.metadata.name)"' | sort
}
client create namespace full
client -n full create deployment full --image=registry.k8s.io/pause:3.10 --replicas=80
client -n full set resources deployment/full --requests=memory=96Mi
no_room() { [ -n "$(client -n full get pods --field-selector=status.phase=Pending -o name)" ]; }
until_true 600 "the node has no memory left" no_room
sleep 60
running_pods > "${work}/before"
old_workload waiting "${redis}"
scan_waits() {
    client -n trivy-system get pods --field-selector=status.phase=Pending -o name | grep -q scan-vulnerabilityreport
}
until_true 600 "a scan job waits for room" scan_waits
sleep 120
running_pods > "${work}/after"
gone=$(comm -23 "${work}/before" "${work}/after")
[ -z "${gone}" ] || fail "pods left to make room for a scan: ${gone}"
client delete namespace full --wait --timeout=5m
until_true 900 "the scan runs once there is room" reported waiting

step "the services cluster's scanner takes over"
manifest services "${KUBEHENGE_E2E_ENDPOINT}" "${KUBEHENGE_E2E_ADDRESSES}" 3 6144 '      - name: servicesHost
        value: {registry: {enabled: false}, scanning: true}' > "${work}/services.yaml"
services_up
offered() { [ "$(record scanningState)" = ready ]; }
until_true 900 "the services cluster to offer its scanner" offered
until_true 900 "the cluster to use the shared scanner" scans_shared
old_workload shared "${nginx}"
until_true 900 "a report through the shared scanner" reported shared

step "with the services gone, the cluster scans on its own again"
services_down
until_true 900 "the cluster to use a scanner of its own" scans_alone
old_workload alone "${redis}"
until_true 1200 "a report without the services cluster" reported alone

step "delete, then remove the address and CA"
webhook_retried kubectl -n "${ns}" annotate cluster/client kubehenge.dev/allow-deletion=true > /dev/null
webhook_retried kubectl -n "${ns}" delete cluster/client --wait --timeout=30m
kubectl -n kubehenge-system delete configmap/kubehenge-services secret/kubehenge-services
kubectl delete namespace "${ns}" --wait --timeout=5m

printf '\nPASS\n'

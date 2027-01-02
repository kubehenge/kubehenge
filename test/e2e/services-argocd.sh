#!/bin/sh
set -eu

: "${KUBEHENGE_E2E_CLIENT_ADDRESSES:?}" "${KUBEHENGE_E2E_CLIENT_ENDPOINT:?}"

# shellcheck source=common.sh
. "$(dirname "$0")/common.sh"
# shellcheck source=services-common.sh
. "$(dirname "$0")/services-common.sh"

gitops() { printf '      - name: gitops\n        value: {enabled: %s, engine: %s, repository: {url: "https://github.com/argoproj/argocd-example-apps.git", revision: master, path: guestbook}}\n' "$1" "$2"; }
services_manifest() {
    manifest services "${KUBEHENGE_E2E_ENDPOINT}" "${KUBEHENGE_E2E_ADDRESSES}" 3 6144 "      - name: servicesHost
        value: {registry: {enabled: true, sizeGiB: 10}, gitops: true}
$(gitops true argocd)"
}
client_manifest() {
    manifest client "${KUBEHENGE_E2E_CLIENT_ENDPOINT}" "${KUBEHENGE_E2E_CLIENT_ADDRESSES}" 3 5120 "$(gitops "$1" shared)"
}

hub() { kubectl --kubeconfig "${work}/services.kubeconfig" -n argocd "$@"; }
guestbook() { kubectl --kubeconfig "${work}/client.kubeconfig" -n default "$@"; }
deployed() {
    kubeconfig_of services
    hub wait --for=create "application/${ns}.client" --timeout=20m
    hub patch "application/${ns}.client" --type=merge -p '{"spec":{"destination":{"namespace":"default"}}}'
    guestbook wait --for=create deployment/guestbook-ui --timeout=15m
}

step "a one-node Talos services cluster that offers its Argo CD"
kubectl create namespace "${ns}"
services_manifest > "${work}/services.yaml"
services_up

step "another cluster is deployed to from the shared Argo CD, and nowhere else"
client_manifest true > "${work}/client.yaml"
webhook_retried kubectl apply -f "${work}/client.yaml"
kubectl -n "${ns}" wait --for=condition=SharedArgoCDConnected cluster/client --timeout=30m
kubeconfig_of client
deployed
hub get "application/${ns}.client" -o json |
    jq '{apiVersion, kind, metadata: {name: "elsewhere", namespace: "argocd"}, spec: (.spec | .destination.server = "https://kubernetes.default.svc")}' |
    hub apply -f -
hub wait --for=jsonpath='{.status.conditions[0].type}'=InvalidSpecError application/elsewhere --timeout=5m
hub delete application/elsewhere

step "the services cluster made again gets the cluster's entries back"
services_down
services_up
guestbook delete deployment/guestbook-ui
deployed

step "moved out of the shared Argo CD, what it deployed stays"
client_manifest false > "${work}/client.yaml"
webhook_retried kubectl apply -f "${work}/client.yaml"
hub wait --for=delete "application/${ns}.client" --timeout=10m
guestbook get deployment/guestbook-ui
webhook_retried kubectl -n "${ns}" annotate cluster/client kubehenge.dev/allow-deletion=true > /dev/null
webhook_retried kubectl -n "${ns}" delete cluster/client --wait --timeout=30m

step "delete, then remove the address and CA"
services_down
kubectl -n kubehenge-system delete configmap/kubehenge-services secret/kubehenge-services
kubectl delete namespace "${ns}" --wait --timeout=5m

printf '\nPASS\n'

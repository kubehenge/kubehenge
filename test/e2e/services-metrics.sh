#!/bin/sh
set -eu

# shellcheck source=common.sh
. "$(dirname "$0")/common.sh"
# shellcheck source=services-common.sh
. "$(dirname "$0")/services-common.sh"
: "${KUBEHENGE_E2E_CLIENT_ADDRESSES:?}" "${KUBEHENGE_E2E_CLIENT_ENDPOINT:?}"

# 3 vCPUs and 5352 MiB are the least a Talos control plane without workers is accepted with for monitoring, logs and
# the cert-manager they bring. Rancher's agent, which the proof does not need, would ask for 512 MiB more.
addons='      - name: rancher
        value: {register: false}
      - name: monitoring
        value: {enabled: true}
      - name: logs
        value: {enabled: true, sizeGiB: 5}'
host_variables="      - name: servicesHost
        value: {registry: {enabled: false}, metrics: true, logs: true}
${addons}"

step "a one-node services cluster that takes metrics and logs"
kubectl create namespace "${ns}"
manifest services "${KUBEHENGE_E2E_ENDPOINT}" "${KUBEHENGE_E2E_ADDRESSES}" 3 5352 "${host_variables}" > "${work}/services.yaml"
services_up
both_offered() { [ "$(record metricsState)/$(record logsState)" = ready/ready ]; }
until_true 900 "the services cluster to take metrics and logs" both_offered

step "another cluster sends its metrics and logs under its own name"
# The working sets of the services cluster's Prometheus and Loki, in MiB.
central_memory() {
    node=$(KUBECONFIG="${work}/services.kubeconfig" kubectl get nodes -o jsonpath='{.items[0].metadata.name}')
    KUBECONFIG="${work}/services.kubeconfig" kubectl get --raw "/api/v1/nodes/${node}/proxy/stats/summary" |
        jq '[.pods[] | select(.podRef.name | startswith("prometheus-") or . == "loki-0") | .memory.workingSetBytes] | add / 1048576 | floor'
}
kubeconfig_of services
before=$(central_memory)
manifest client "${KUBEHENGE_E2E_CLIENT_ENDPOINT}" "${KUBEHENGE_E2E_CLIENT_ADDRESSES}" 3 5352 "${addons}" > "${work}/client.yaml"
webhook_retried kubectl apply -f "${work}/client.yaml"
kubectl -n "${ns}" wait --for=condition=ServicesConnected cluster/client --timeout=45m
kubectl -n "${ns}" wait --for=condition=Available cluster/client --timeout=45m
metrics_arrive() {
    seen=$(KUBECONFIG="${work}/services.kubeconfig" kubectl get --raw \
        "/api/v1/namespaces/monitoring/services/http:kube-prometheus-stack-prometheus:9090/proxy/api/v1/query?query=count(up%7Bcluster%3D%22${ns}.client%22%7D)" 2>&1)
    printf '%s' "${seen}" | jq -e '.data.result | length > 0' > /dev/null 2>&1
}
until_true 900 "the client's metrics at the services cluster" metrics_arrive
KUBECONFIG="${work}/services.kubeconfig" kubectl -n logging port-forward statefulset/loki :3100 > "${work}/forward" 2>&1 &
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

step "delete, then remove the address and CA"
webhook_retried kubectl -n "${ns}" annotate cluster/services kubehenge.dev/allow-deletion=true > /dev/null
webhook_retried kubectl -n "${ns}" delete cluster/services --wait --timeout=30m
kubectl -n kubehenge-system delete configmap/kubehenge-services secret/kubehenge-services
kubectl delete namespace "${ns}" --wait --timeout=5m

printf '\nPASS\n'

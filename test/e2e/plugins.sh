#!/bin/sh
# shellcheck disable=SC2310 # each helper used in a condition ends in the command whose status is the answer.
set -eu

: "${KUBECONFIG:?KUBECONFIG must point at the management cluster}"
: "${KUBEHENGE_PROXMOX_URL:?}" "${KUBEHENGE_PROXMOX_TOKEN:?}"
: "${KUBEHENGE_E2E_BRIDGE:?}" "${KUBEHENGE_E2E_PREFIX:?}" "${KUBEHENGE_E2E_GATEWAY:?}" "${KUBEHENGE_E2E_DNS:?}" "${KUBEHENGE_E2E_STORAGE:?}"
: "${KUBEHENGE_E2E_EAST_ADDRESSES:?}" "${KUBEHENGE_E2E_EAST_ENDPOINT:?}" "${KUBEHENGE_E2E_WEST_ADDRESSES:?}" "${KUBEHENGE_E2E_WEST_ENDPOINT:?}"
: "${KUBEHENGE_E2E_VERSION:?}" "${KUBEHENGE_E2E_INDEX_ADDRESS:?the address of this machine the management cluster reaches}"

# shellcheck source=common.sh
. "$(dirname "$0")/common.sh"

repo=$(cd "$(dirname "$0")/../.." && pwd)
kubehenge=${KUBEHENGE_E2E_CLI:-${repo}/dist/kubehenge}
[ -x "${kubehenge}" ] || make -s -C "${repo}" build
work=$(mktemp -d)
ns=e2e-plugins-$(head -c 4 /dev/urandom | od -An -tx1 | tr -d ' \n')
system='kubehenge-system'
plugin=kubehenge.headlamp
port=${KUBEHENGE_E2E_INDEX_PORT:-8945}
index_url="https://${KUBEHENGE_E2E_INDEX_ADDRESS}:${port}"
server_pid=
interface_pid=
revision=
controller_logs() { [ -n "$(kubectl -n "${system}" logs deployment/kubehenge-controller --tail=1 2> /dev/null)" ]; }
cleanup() {
    status=$?
    [ -z "${server_pid}" ] || kill "${server_pid}" 2> /dev/null || true
    [ -z "${interface_pid}" ] || kill "${interface_pid}" 2> /dev/null || true
    if [ "${status}" -ne 0 ]; then
        printf '\nleaving the clusters in %s for inspection; delete them with: kubectl -n %s annotate clusters --all kubehenge.dev/allow-deletion=true && kubectl delete namespace %s\n' "${ns}" "${ns}" "${ns}"
        kubectl -n "${system}" get plugins.kubehenge.dev "${plugin}" -o yaml || true
        tail -n 40 "${work}/site.log" || true
    elif [ -n "${revision}" ]; then
        kubectl -n "${system}" rollout undo deployment/kubehenge-controller --to-revision="${revision}" || true
        kubectl -n "${system}" rollout status deployment/kubehenge-controller --timeout=10m || true
        until_true 120 "the controller put back writes its log" controller_logs
    fi
    rm -rf "${work}"
}
trap cleanup EXIT

mkdir "${work}/site"
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 -subj /CN=kubehenge-e2e-plugins \
    -addext "subjectAltName = IP:${KUBEHENGE_E2E_INDEX_ADDRESS}" -keyout "${work}/tls.key" -out "${work}/tls.crt" 2> /dev/null
openssl genpkey -algorithm ed25519 -out "${work}/index.key"
openssl genpkey -algorithm ed25519 -out "${work}/other.key"
public_key=$(openssl pkey -in "${work}/index.key" -pubout -outform DER | tail -c 32 | base64 -w0)

# plugin_version VERSION VALUE writes the bundled file as that version, with one more chart value.
plugin_version() {
    sed -e "s/^version: .*/version: $1/" -e 's/^requires: .*/requires: ">=0.1.0"/' -e "s/^    values:\$/&\\n      $2/" \
        "${repo}/charts/kubehenge/plugins/headlamp.yaml" > "${work}/site/headlamp-$1.yaml"
}
# publish SERIAL KEY VERSION... writes the index listing those versions, signed with KEY.
publish() {
    serial=$1 key=$2
    shift 2
    {
        printf 'apiVersion: kubehenge.dev/v1beta1\nkind: PluginIndexFile\nserial: %s\nexpires: 2099-01-01T00:00:00Z\n' "${serial}"
        printf 'plugins:\n  - name: %s\n    publisher: kubehenge\n    publicKey: %s\n    versions:\n' "${plugin}" "${public_key}"
        for v in "$@"; do
            sum=$(sha256sum "${work}/site/headlamp-${v}.yaml" | cut -d ' ' -f 1)
            printf '      - {version: %s, url: "%s/headlamp-%s.yaml", sha256: %s}\n' "${v}" "${index_url}" "${v}" "${sum}"
        done
    } > "${work}/site/index.yaml"
    { printf 'kubehenge.dev/plugin\n' && cat "${work}/site/index.yaml"; } > "${work}/signed"
    openssl pkeyutl -sign -rawin -inkey "${work}/${key}" -in "${work}/signed" | base64 -w0 > "${work}/site/index.yaml.sig"
}
plugin_version 1.0.1 'podLabels: {e2e-plugin: "1.0.1"}'
plugin_version 1.0.2 'replicaCount: -1'
plugin_version 1.0.3 'podLabels: {e2e-plugin: "1.0.3"}'
bundled=$(sed -n 's/^version: //p' "${repo}/charts/kubehenge/plugins/headlamp.yaml")
cp "${repo}/charts/kubehenge/plugins/headlamp.yaml" "${work}/site/headlamp-${bundled}.yaml"
publish 1 index.key "${bundled}"

python3 -c '
import http.server, ssl, sys, functools
handler = functools.partial(http.server.SimpleHTTPRequestHandler, directory=sys.argv[1])
s = http.server.ThreadingHTTPServer((sys.argv[2], int(sys.argv[3])), handler)
c = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER); c.load_cert_chain(sys.argv[4], sys.argv[5])
s.socket = c.wrap_socket(s.socket, server_side=True)
s.serve_forever()' "${work}/site" "${KUBEHENGE_E2E_INDEX_ADDRESS}" "${port}" "${work}/tls.crt" "${work}/tls.key" > "${work}/site.log" 2>&1 &
server_pid=$!
until_true 30 "the index server answers" curl -sS --fail --cacert "${work}/tls.crt" -o /dev/null "${index_url}/index.yaml"

plugin_field() { kubectl -n "${system}" get plugins.kubehenge.dev "${plugin}" -o json | jq -r "$1 // empty"; }
plugin_is() { [ "$(plugin_field "$1")" = "$2" ]; }
plugin_says() { plugin_field "$1" | grep -q -- "$2"; }
# The index is read once a day, and again once the time of the last look is gone.
look_again() {
    kubectl -n "${system}" patch plugins.kubehenge.dev "${plugin}" --subresource=status --type=merge -p '{"status":{"checked":null}}' > /dev/null
    until_true 120 "the controller reads the index" sh -c "kubectl -n ${system} get plugins.kubehenge.dev ${plugin} -o jsonpath='{.status.checked}' | grep -q ."
}
runs() { kubectl -n "${ns}" get "helmchartproxy/$1-headlamp" -o json | jq -r '.metadata.annotations["kubehenge.dev/plugin-version"] // empty'; }
cluster_runs() { [ "$(runs "$1")" = "$2" ]; }
release_ready() {
    kubectl -n "${ns}" get helmreleaseproxies -l "cluster.x-k8s.io/cluster-name=$1" -o json |
        jq -e --arg r "${2:-headlamp}" '[.items[] | select(.spec.releaseName == $r) | .status.conditions[]? | select(.type == "Ready" and .status == "True")] | length == 1' > /dev/null
}
# window CLUSTER HOURS puts the upgrade window HOURS from now: 0 is closed (the zone is 12 h ahead), 12 open.
window() {
    hour=$(date -u +%H)
    start=$(printf '%02d:00' $(((${hour#0} + $2) % 24)))
    vars=$(kubectl -n "${ns}" get "cluster/$1" -o json |
        jq -c --arg s "${start}" '[.spec.topology.variables[] | select(.name != "upgrades")] +
            [{name: "upgrades", value: {mode: "off", nodeImages: true, window: {start: $s, durationMinutes: 120, timeZone: "Etc/GMT-12"}}}]')
    webhook_retried kubectl -n "${ns}" patch "cluster/$1" --type=merge -p "{\"spec\":{\"topology\":{\"variables\":${vars}}}}" > /dev/null
}
spec() { kubectl -n "${system}" patch plugins.kubehenge.dev "${plugin}" --type=merge -p "{\"spec\":$1}" > /dev/null; }

step "point the controller at the test's index and key"
revision=$(kubectl -n "${system}" get deployment/kubehenge-controller -o json | jq -r '.metadata.annotations["deployment.kubernetes.io/revision"]')
kubectl -n "${system}" create configmap e2e-plugin-ca --from-file=ca.crt="${work}/tls.crt" --dry-run=client -o yaml | kubectl apply -f -
kubectl -n "${system}" patch deployment/kubehenge-controller --type=json -p "[
    {\"op\":\"add\",\"path\":\"/spec/template/spec/containers/0/args/-\",\"value\":\"--plugin-index=${index_url}/index.yaml\"},
    {\"op\":\"add\",\"path\":\"/spec/template/spec/containers/0/args/-\",\"value\":\"--plugin-index-key=${public_key}\"},
    {\"op\":\"add\",\"path\":\"/spec/template/spec/volumes/-\",\"value\":{\"name\":\"e2e-plugin-ca\",\"configMap\":{\"name\":\"e2e-plugin-ca\"}}},
    {\"op\":\"add\",\"path\":\"/spec/template/spec/containers/0/volumeMounts/-\",\"value\":{\"name\":\"e2e-plugin-ca\",\"mountPath\":\"/etc/e2e-plugin-ca\"}}]"
kubectl -n "${system}" set env deployment/kubehenge-controller SSL_CERT_DIR=/etc/e2e-plugin-ca
kubectl -n "${system}" rollout status deployment/kubehenge-controller --timeout=10m
until_true 300 "the plugin's object" kubectl -n "${system}" get plugins.kubehenge.dev "${plugin}" -o name

step "two one-node k3s clusters with Headlamp"
kubectl create namespace "${ns}"
dns_servers=$(printf '%s' "${KUBEHENGE_E2E_DNS}" | jq -R 'split(",")')
release_mirror=$(release_mirror_variable)
cluster() {
    addresses=$(printf '%s' "$3" | jq -R 'split(",")')
    cat > "${work}/$1.yaml" << EOF
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: $1
  namespace: ${ns}
spec:
  topology:
    classRef:
      name: kubehenge-k3s
      namespace: kubehenge-system
    version: ${KUBEHENGE_E2E_VERSION}
    controlPlane:
      replicas: 1
    variables:
${own_registry}
      - name: controlPlaneEndpoint
        value: $2
      - name: network
        value:
          bridge: ${KUBEHENGE_E2E_BRIDGE}
          addresses: ${addresses}
          prefix: ${KUBEHENGE_E2E_PREFIX}
          gateway: ${KUBEHENGE_E2E_GATEWAY}
          dnsServers: ${dns_servers}
      - name: storage
        value: ${KUBEHENGE_E2E_STORAGE}
      - name: controlPlaneMachine
        value: {cores: ${KUBEHENGE_E2E_CORES:-3}, memoryMiB: ${KUBEHENGE_E2E_MEMORY:-5120}}
      - name: headlamp
        value: {enabled: true}
${release_mirror}
EOF
    webhook_retried kubectl apply -f "${work}/$1.yaml"
}
cluster east "${KUBEHENGE_E2E_EAST_ENDPOINT}" "${KUBEHENGE_E2E_EAST_ADDRESSES}"
cluster west "${KUBEHENGE_E2E_WEST_ENDPOINT}" "${KUBEHENGE_E2E_WEST_ADDRESSES}"
for c in east west; do
    kubectl -n "${ns}" wait --for=condition=Available "cluster/${c}" --timeout=40m
    until_true 900 "${c}'s Headlamp is Ready" release_ready "${c}"
done

step "a newer version waits while every window is closed"
window east 0
window west 0
publish 2 index.key 1.0.1
look_again
until_true 300 "1.0.1 is next" plugin_is .status.candidate 1.0.1
sleep 90
before=$(runs east)
[ "${before}" != 1.0.1 ] && [ "$(runs west)" = "${before}" ] || fail "a cluster took 1.0.1 outside its window"

step "it goes to one cluster in its window, then to the other in its own"
window east 12
until_true 900 "east runs 1.0.1" cluster_runs east 1.0.1
until_true 900 "1.0.1 is proven on east" plugin_is .status.version 1.0.1
[ "$(runs west)" = "${before}" ] || fail "west took 1.0.1 outside its window"
window west 12
until_true 900 "west runs 1.0.1" cluster_runs west 1.0.1
until_true 900 "the rollout ends" plugin_is .status.step ""
"${kubehenge}" plugin list | grep -q "^${plugin}  *1\.0\.1" || fail "plugin list does not show 1.0.1"

step "a broken version stops at the first cluster"
spec "{\"order\":[\"${ns}/west\"]}"
publish 3 index.key 1.0.1 1.0.2
look_again
until_true 1800 "1.0.2 is stopped" plugin_is .status.step held
plugin_is '.status.held[0].cluster' "${ns}/west" || fail "1.0.2 was not tried on west first"
cluster_runs east 1.0.1 || fail "east left 1.0.1"
"${kubehenge}" plugin show headlamp | grep -q "^Stopped *1\.0\.2" || fail "plugin show does not name the stopped version"

step "roll back with the command, and let go with kubectl"
"${kubehenge}" plugin rollback headlamp
until_true 900 "west runs 1.0.1 again" cluster_runs west 1.0.1
until_true 900 "west's Headlamp is Ready" release_ready west
spec '{"version":null}'
sleep 90
cluster_runs west 1.0.1 || fail "the stopped version came back"

step "a wrong signature is refused"
publish 4 other.key 1.0.1 1.0.3
look_again
until_true 120 "the status says why" plugin_says .status.look signature
{ cluster_runs east 1.0.1 && cluster_runs west 1.0.1; } || fail "an index with a wrong signature changed a cluster"

step "a plugin from an index of its own, with a setting"
outside=e2e.web
chart_version=$(sed -n 's/^    version: //p' "${repo}/charts/kubehenge/plugins/headlamp.yaml")
image_tag=$(sed -n 's/^        tag: //p' "${repo}/charts/kubehenge/plugins/headlamp.yaml")
cat > "${work}/site/web.yaml" << EOF
apiVersion: kubehenge.dev/v1beta1
kind: PluginFile
name: ${outside}
version: 1.0.0
requires: ">=0.1.0"
title: E2E web
description: A second web page.
license: Apache-2.0
addon:
  charts:
    - release: e2e-web
      namespace: e2e-web
      repository: https://kubernetes-sigs.github.io/headlamp
      chart: headlamp
      version: ${chart_version}
      values:
        image:
          tag: ${image_tag}
  settings:
    type: object
    properties:
      replicaCount: {type: integer, minimum: 1, maximum: 2}
EOF
{
    printf 'apiVersion: kubehenge.dev/v1beta1\nkind: PluginIndexFile\nserial: 1\nexpires: 2099-01-01T00:00:00Z\n'
    printf 'plugins:\n  - name: %s\n    publisher: e2e\n    publicKey: %s\n    versions:\n' "${outside}" "${public_key}"
    printf '      - {version: 1.0.0, url: "%s/web.yaml", sha256: %s}\n' "${index_url}" "$(sha256sum "${work}/site/web.yaml" | cut -d ' ' -f 1)"
} > "${work}/site/outside.yaml"
{ printf 'kubehenge.dev/plugin\n' && cat "${work}/site/outside.yaml"; } > "${work}/signed"
openssl pkeyutl -sign -rawin -inkey "${work}/index.key" -in "${work}/signed" | base64 -w0 > "${work}/site/outside.yaml.sig"
"${kubehenge}" plugin index add e2e "${index_url}/outside.yaml" --key "${public_key}"
offered() { "${kubehenge}" plugin index list | grep -q "${outside}"; }
until_true 600 "the index offers ${outside}" offered
SSL_CERT_FILE="${work}/tls.crt" "${kubehenge}" plugin install "${outside}" --index e2e
# plugins CLUSTER JSON writes the cluster's plugins variable.
plugins() {
    vars=$(kubectl -n "${ns}" get "cluster/$1" -o json |
        jq -c --argjson p "$2" '[.spec.topology.variables[] | select(.name != "plugins")] + [{name: "plugins", value: $p}]')
    webhook_retried kubectl -n "${ns}" patch "cluster/$1" --type=merge -p "{\"spec\":{\"topology\":{\"variables\":${vars}}}}" > /dev/null
}
until_true 600 "east takes ${outside}" plugins east "{\"${outside}\":{\"settings\":{\"replicaCount\":2}}}"
until_true 900 "east's ${outside} is Ready" release_ready east e2e-web
kubectl -n "${ns}" get helmchartproxy/east.e2e-web -o jsonpath='{.spec.valuesTemplate}' | grep -q 'replicaCount: 2' ||
    fail "the setting did not reach the release"

step "the index and the files vanish, and the releases stay"
rm "${work}"/site/*
look_again
until_true 120 "the status says why" plugin_says .status.look "could not be read"
kubectl -n "${system}" rollout restart deployment/kubehenge-controller
kubectl -n "${system}" rollout status deployment/kubehenge-controller --timeout=10m
sleep 90
for c in east west; do
    { cluster_runs "${c}" 1.0.1 && release_ready "${c}"; } || fail "${c}'s Headlamp did not stay as it was"
done
release_ready east e2e-web || fail "east's ${outside} did not stay"

step "taking the key out removes the outside plugin"
if "${kubehenge}" plugin remove "${outside}"; then fail "a plugin in use was removed"; fi
plugins east '{}'
web_gone() { ! kubectl -n "${ns}" get helmchartproxy/east.e2e-web > /dev/null 2>&1; }
until_true 900 "east's ${outside} is removed" web_gone
"${kubehenge}" plugin remove "${outside}"
"${kubehenge}" plugin index remove e2e

step "the command and kubectl hold a version alike"
"${kubehenge}" plugin hold headlamp "${before}"
for c in east west; do until_true 900 "${c} runs ${before}" cluster_runs "${c}" "${before}"; done
spec '{"version":"1.0.1"}'
for c in east west; do until_true 900 "${c} runs 1.0.1" cluster_runs "${c}" 1.0.1; done

step "a dashboard from outside opens on a port of its own"
dashboard=e2e.dash
openssl rand -base64 -out "${work}/dash.key" 32
cat > "${work}/dash.yaml" << EOF
apiVersion: kubehenge.dev/v1beta1
kind: PluginFile
name: ${dashboard}
version: 1.0.0
requires: ">=0.1.0"
title: E2E dashboard
description: A test dashboard.
license: Apache-2.0
addon:
  slot: dashboard
  open: {service: e2e-dash, port: 80}
  charts:
    - release: e2e-dash
      namespace: e2e-dash
      repository: https://kubernetes-sigs.github.io/headlamp
      chart: headlamp
      version: ${chart_version}
      values:
        fullnameOverride: e2e-dash
        image:
          tag: ${image_tag}
EOF
dash_key=$("${kubehenge}" plugin sign "${work}/dash.yaml" --key-file "${work}/dash.key" | tail -n 1)
"${kubehenge}" plugin install "${work}/dash.yaml" --key "${dash_key}"
vars=$(kubectl -n "${ns}" get cluster/east -o json | jq -c --arg d "${dashboard}" '
    [.spec.topology.variables[] | select(.name != "headlamp" and .name != "plugins")] +
    [{name: "headlamp", value: {enabled: false}}, {name: "plugins", value: {($d): {}}}]')
webhook_retried kubectl -n "${ns}" patch cluster/east --type=merge -p "{\"spec\":{\"topology\":{\"variables\":${vars}}}}" > /dev/null
until_true 900 "east's ${dashboard} is Ready" release_ready east e2e-dash

# The chart only installs the Service: an echo server behind it shows what reaches a dashboard.
kubectl -n "${ns}" get secret east-kubeconfig -o jsonpath='{.data.value}' | base64 -d > "${work}/east"
east() { kubectl --kubeconfig "${work}/east" -n e2e-dash "$@"; }
east apply -f - << EOF
apiVersion: v1
kind: Pod
metadata:
  name: echo
  labels: {app: echo}
spec:
  securityContext: {runAsNonRoot: true, runAsUser: 65532, seccompProfile: {type: RuntimeDefault}}
  containers:
    - name: echo
      image: ${agnhost}
      args: [netexec, --http-port=8080]
      ports: [{name: http, containerPort: 8080}]
      securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: [ALL]}}
EOF
east wait --for=condition=Ready pod/echo --timeout=10m
east patch service e2e-dash --type=json -p '[{"op":"replace","path":"/spec/selector","value":{"app":"echo"}}]'

ca="${work}/interface.crt"
ui=https://127.0.0.1:18443
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 -subj /CN=127.0.0.1 \
    -addext subjectAltName=IP:127.0.0.1 -keyout "${work}/interface.key" -out "${ca}" 2> /dev/null
"${kubehenge}" serve --listen 127.0.0.1:18443 --namespace "${ns}" \
    --tls-cert "${ca}" --tls-key "${work}/interface.key" > "${work}/interface.log" 2>&1 &
interface_pid=$!
until_true 60 "the interface answers" answers
body=$(jq -n --arg t "${KUBEHENGE_PROXMOX_TOKEN}" '($t | index("=")) as $i | {id: $t[:$i], secret: $t[$i + 1:]}')
expect 200 "signing in" request "${work}/ui.jar" -H 'Content-Type: application/json' -d "${body}" "${ui}/api/session/token"
csrf=$(jq -r .csrf "${work}/body")
opens() {
    post "${work}/ui.jar" "${csrf}" "${ui}/api/clusters/${ns}/east/dashboard" '{}' &&
        url=$(jq -er .url "${work}/body") &&
        request "${work}/ui.jar" "${url}header?key=Cookie" && [ "$(cat "${work}/status")" = 200 ]
}
until_true 600 "the dashboard opens through its port" opens
[ -z "$(tr -d '[:space:]"' < "${work}/body")" ] || fail_with_body "the dashboard got a cookie"
expect 401 "the dashboard without a session" request "${work}/none.jar" "${url}header?key=Cookie"

step "delete the clusters"
for c in east west; do
    webhook_retried kubectl -n "${ns}" annotate "cluster/${c}" kubehenge.dev/allow-deletion=true > /dev/null
    webhook_retried kubectl -n "${ns}" delete "cluster/${c}" --wait --timeout=30m
done
kubectl delete namespace "${ns}" --wait --timeout=5m

printf '\nPASS\n'

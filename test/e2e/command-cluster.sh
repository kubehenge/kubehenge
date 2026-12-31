#!/bin/sh
# Sourced by workload-cluster.sh while its interface serves the cluster to an API token: what a
# person does with a running cluster through the command and the interface's routes, each checked on
# the cluster itself.

# shellcheck disable=SC2154,SC2016 # the sourcing test's variables, and jq's.

annotation() { kubectl -n "${ns}" get "$1" -o json | jq -er --arg k "$2" '.metadata.annotations[$k]'; }
unannotated() {
    kubectl -n "${ns}" get "$1" -o json | jq -e --arg k "$2" '.metadata.annotations // {} | has($k) | not' > /dev/null
}
# health_shows <jq filter> [jq arguments...]: whether the health `cluster health` prints passes it. The
# command exits 2 for a cluster that is not healthy.
health_shows() {
    health_status=0
    kh health "${name}" -o json > "${work}/health.json" || health_status=$?
    { [ "${health_status}" = 0 ] || [ "${health_status}" = 2 ]; } && jq -e "$@" "${work}/health.json" > /dev/null
}
pod_log_read() {
    checks_fetch "/api/clusters/${ns}/${name}/pods/kube-system/${dns_pod}/logs?container=coredns" > "${work}/pod-log.json" &&
        jq -e '.lines | length > 0' "${work}/pod-log.json" > /dev/null
}

step "looking at ${name} as its owner: health, events, a pod's log and a machine's boot log"
worker=$(kubectl -n "${ns}" get machines -l "cluster.x-k8s.io/cluster-name=${name},cluster.x-k8s.io/deployment-name" \
    -o jsonpath='{.items[0].metadata.name}')
# shellcheck disable=SC2310 # polled with set -e off, so a failed request is only a retry.
until_true 300 "the health naming the worker ready" health_shows --arg m "${worker}" 'any(.nodes.items[]; .machine == $m and .ready)'
checks_fetch "/api/clusters/${ns}/${name}/events?since=1970-01-01T00:00:00Z" | jq -e 'length > 0' > /dev/null ||
    fail "the interface shows no event of the cluster"
dns_pod=$(wl -n kube-system get pods -l k8s-app=kube-dns -o jsonpath='{.items[0].metadata.name}')
# shellcheck disable=SC2310 # polled with set -e off, so a failed request is only a retry.
until_true 120 "the interface reading CoreDNS's log" pod_log_read
wl -n kube-system logs "${dns_pod}" -c coredns > "${work}/pod.log"
first_line=$(jq -r '.lines[0]' "${work}/pod-log.json")
grep -qF -- "${first_line}" "${work}/pod.log" || fail "the interface's log of ${dns_pod} is not the pod's: ${first_line}"
kh machine boot-log "${name}" "${worker}" --refresh > "${work}/boot-log.txt"
awk '/^--- / { section = 1; next } section && NF && !/^could not be read/ { found = 1 } END { exit !found }' "${work}/boot-log.txt" ||
    fail "kubehenge read nothing of ${worker}'s boot log: $(cat "${work}/boot-log.txt")"

step "silence the cluster and a machine, then replace and keep it, and forget refused for a machine not being deleted"
"${kubehenge}" silence "${name}" --for 1h -n "${ns}"
annotation "cluster/${name}" kubehenge.dev/silence > /dev/null || fail "the cluster carries no silence"
# shellcheck disable=SC2310 # polled with set -e off, so a failed request is only a retry.
until_true 60 "every node silenced" health_shows '(.nodes.items | length > 0) and all(.nodes.items[]; .silenced != null)'
"${kubehenge}" unsilence "${name}" -n "${ns}"
unannotated "cluster/${name}" kubehenge.dev/silence || fail "the cluster's silence stays"
"${kubehenge}" silence "${name}" --machine "${worker}" --for 1h -n "${ns}"
annotation "machine/${worker}" kubehenge.dev/silence > /dev/null || fail "${worker} carries no silence"
# shellcheck disable=SC2310 # polled with set -e off, so a failed request is only a retry.
until_true 60 "only ${worker} silenced" health_shows --arg m "${worker}" \
    'any(.nodes.items[]; .machine == $m) and all(.nodes.items[]; (.silenced != null) == (.machine == $m))'
"${kubehenge}" unsilence "${name}" --machine "${worker}" -n "${ns}"
unannotated "machine/${worker}" kubehenge.dev/silence || fail "${worker}'s silence stays"
# Cluster API leaves a paused machine alone, so the replacement cannot begin before it is taken back.
webhook_retried kubectl -n "${ns}" annotate "machine/${worker}" cluster.x-k8s.io/paused=true > /dev/null
kh machine replace "${name}" "${worker}" --yes
annotation "machine/${worker}" cluster.x-k8s.io/remediate-machine > /dev/null || fail "${worker} is not marked to be replaced"
kh machine keep "${name}" "${worker}"
unannotated "machine/${worker}" cluster.x-k8s.io/remediate-machine || fail "${worker} stays marked to be replaced"
webhook_retried kubectl -n "${ns}" annotate "machine/${worker}" cluster.x-k8s.io/paused- > /dev/null
# A machine stuck deleting takes too long to make, so the write that forgets one is only tried out.
webhook_retried creator -n "${ns}" annotate "machine/${worker}" "kubehenge.dev/forget-machine=${worker}" --dry-run=server > /dev/null ||
    fail "the interface's account may not ask to forget ${worker}"
if refusal=$(kh machine forget "${name}" "${worker}" --yes 2>&1); then
    fail "a machine that is not being deleted was forgotten"
fi
printf '%s' "${refusal}" | grep -qF 'is not being deleted' || fail "forget was refused for another reason: ${refusal}"

step "a credential, the support bundle, the exported spec and the activity of ${name}"
credential=e2e-command-credential-value
printf %s "${credential}" | kh credential set "${name}" dns01 --from-file -
held=$(kubectl -n "${ns}" get secret "${name}.dns01" -o json | jq -r '.data.token | @base64d')
[ "${held}" = "${credential}" ] || fail "the Secret of the credential does not hold its value"
"${kubehenge}" diagnose "${name}" -n "${ns}" --file "${work}/interface-bundle.tar.gz"
mkdir "${work}/interface-bundle"
tar -xzf "${work}/interface-bundle.tar.gz" -C "${work}/interface-bundle"
grep -rqx 'kind: Cluster' "${work}/interface-bundle" || fail "the interface's bundle holds no Cluster"
printf '%s\n' "${credential}" "$(printf %s "${credential}" | base64)" | cat - "${work}/known-secrets" > "${work}/bundle-secrets"
leaked=$(grep -rlF -f "${work}/bundle-secrets" "${work}/interface-bundle" || true)
[ -z "${leaked}" ] || fail "the interface's bundle holds a secret in ${leaked}"
kh export "${name}" -f "${work}/spec.yaml"
! grep -qF -f "${work}/bundle-secrets" "${work}/spec.yaml" || fail "the exported spec holds a secret"
# No command only checks a spec, so the dry run goes to the route `cluster create --from` asks first.
# The copy gets addresses of its own, since the running cluster's are refused.
free=${KUBEHENGE_E2E_GATEWAY%.*}
sed -e "s/^  name: ${name}\$/  name: ${name}-copy/" -e "s/${KUBEHENGE_E2E_ENDPOINT}\$/${free}.60/" \
    -e "s/^\( *- \)${KUBEHENGE_E2E_ADDRESSES%%,*}\$/\1${free}.61-${free}.69/" "${work}/spec.yaml" > "${work}/copy.yaml"
grep -qx "  name: ${name}-copy" "${work}/copy.yaml" || fail "the exported spec names no cluster ${name}"
jq -n --rawfile spec "${work}/copy.yaml" '{spec: $spec}' |
    curl -sS --fail-with-body --max-time 120 --cacert "${work}/interface.crt" -H "Authorization: PVEAPIToken=${token}" \
        -H 'Content-Type: application/json' --data-binary @- -o "${work}/copy.json" 'https://127.0.0.1:18443/api/cluster-specs?dryRun=All' ||
    fail "a copy of the exported cluster would not be created: $(cat "${work}/copy.json")"
# shellcheck disable=SC2310 # absent's answer is what is checked.
absent kubectl -n "${ns}" get cluster "${name}-copy" || fail "the dry run created ${name}-copy"
kh credential delete "${name}" dns01
# shellcheck disable=SC2310 # absent's answer is what is checked.
absent kubectl -n "${ns}" get secret "${name}.dns01" || fail "the deleted credential's Secret stays"
"${kubehenge}" appliance activity --cluster "${ns}/${name}" --days 1 -o json > "${work}/activity.json"
for what in 'silence changed' 'machine changed' 'stored credential' 'removed credential'; do
    jq -e --arg u "${token%%=*}" --arg w "${what}" 'any(.entries[]; .user == $u and .what == $w)' "${work}/activity.json" > /dev/null ||
        fail "the cluster's activity does not say that ${token%%=*} did: ${what}"
done

step "an add-on switched on and off with kubehenge cluster addon"
kh addon enable "${name}" headlamp
headlamp_runs() { wl -n headlamp rollout status deployment/headlamp --timeout=1s > /dev/null 2>&1; }
until_true 600 "Headlamp running in the cluster" headlamp_runs
kh addon disable "${name}" headlamp
until_true 600 "Headlamp gone from the cluster" absent wl -n headlamp get deployment/headlamp

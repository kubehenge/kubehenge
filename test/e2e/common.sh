#!/bin/sh

# The appliance tests' helpers below read variables each test sets, and set $csrf for it.
# shellcheck disable=SC2154,SC2034

# renovate: datasource=docker depName=registry.k8s.io/e2e-test-images/agnhost
agnhost=registry.k8s.io/e2e-test-images/agnhost:2.68.0@sha256:bca0907778bb7505ffc553c3cc7ff58d0d532ba5529797546e080e931b25d062
# renovate: datasource=docker depName=registry.k8s.io/pause
pause_image=registry.k8s.io/pause:3.10.2@sha256:f548e0e8e3dc1896ca956272154dde3314e8cc4fde0a57577ee9fa1c63f5baf4
# renovate: datasource=docker depName=docker.io/gitea/gitea
gitea=docker.io/gitea/gitea:28.5.0-rootless@sha256:90653821ae0010ec43d8cc186521dc4a967f24c48b28cece3200468e5409da06
export agnhost pause_image gitea
gitops_fixture_pods='e2e-lb/web e2e-mesh/server e2e-mesh/client e2e-plain/client e2e-git/client'
# shellcheck disable=SC2034 # read by test/unit/lane-sizing.sh.
earlier_fixture_pods='e2e-policy/server e2e-policy/client e2e-health/crasher e2e-ingress/web e2e-dual/web e2e-dual/client e2e-certs/web e2e-acme/client e2e-drain/held e2e-dns/client'
agnhost_request_mib=16
gitea_request_mib=128
word_count() {
    echo "$#"
}
# shellcheck disable=SC2086 # one pod per word.
gitops_agnhost_pods=$(word_count ${gitops_fixture_pods})

worker_fixtures() {
    worker_memory_fixtures=0
    if [ "$1" = true ]; then
        worker_memory_fixtures=$((gitea_request_mib + gitops_agnhost_pods * agnhost_request_mib))
    fi
}

worker_need_for() {
    worker_fixtures "$3"
    printf '%s' "$1" | jq -r --argjson on "$2" --argjson fixtures "${worker_memory_fixtures}" --arg cni "${4:-}" '
        (.metadata.annotations["kubehenge.dev/addon-memory"] | fromjson) as $addon
        | (.metadata.annotations["kubehenge.dev/node-memory"] | fromjson) as $node
        | (.metadata.annotations["kubehenge.dev/cni-memory"] // "{}" | fromjson) as $cnis
        | $node.worker + ($cnis[$cni] // 0) + ([$on[] | $addon[.]] | add) + $fixtures'
}

worker_memory_for() {
    worker_fixtures "$3"
    printf '%s' "$1" | jq -r --argjson on "$2" --argjson fixtures "${worker_memory_fixtures}" --arg cni "${4:-}" '
        (.metadata.annotations["kubehenge.dev/addon-memory"] | fromjson) as $addon
        | (.metadata.annotations["kubehenge.dev/node-memory"] | fromjson) as $node
        | (.metadata.annotations["kubehenge.dev/addon-memory-requests"] | fromjson) as $requests
        | (.metadata.annotations["kubehenge.dev/node-memory-requests"] | fromjson) as $requested
        | (.metadata.annotations["kubehenge.dev/cni-memory-requests"] // "{}" | fromjson) as $cnis
        | (.metadata.annotations["kubehenge.dev/cni-memory"] // "{}" | fromjson) as $cnis_use
        | [(.spec.variables[] | select(.name == "workerMachine") | .schema.openAPIV3Schema.properties.memoryMiB.minimum),
            $node.worker + ($cnis_use[$cni] // 0) + ([$on[] | $addon[.]] | add) + $fixtures,
            (($requested.worker + ($requested.workers // 0) + ($cnis[$cni] // 0) + ([$on[] | if . == "argocd" then ([$requests.argocd, $requests.flux] | max) else $requests[.] end] | add) + $fixtures) / 8 | ceil) * 8]
        | max'
}
# renovate: datasource=github-release-attachments depName=seaweedfs/seaweedfs
SEAWEEDFS_VERSION=4.58
SEAWEEDFS_SHA256=3cb3b788cd8fee3405599af32ac06a47f19d9087b4beed57239befe765f2b7d7

e2e_started=$(date +%s)
step() {
    elapsed=$(($(date +%s) - e2e_started))
    printf '\n== [%d:%02d] %s\n' $((elapsed / 60)) $((elapsed % 60)) "$*"
}
fail() {
    printf 'FAIL: %s\n' "$*" >&2
    exit 1
}

until_true() {
    limit=$(($(date +%s) + $1)) what=$2 pause=2 seen=
    shift 2
    until "$@"; do
        now=$(date +%s)
        [ "${now}" -lt "${limit}" ] || fail "timed out: ${what}${seen:+; last seen: ${seen}}"
        sleep "${pause}"
        pause=$((pause < 8 ? pause * 2 : 10))
    done
}

# kubectl chooses the port: a guessed one can be another program's, which curl would then read.
await_forward() {
    forward_log=$1 forward_pid=$2
    until_true 60 "a port-forward listening" forward_listening
    forward_port=$(sed -n 's/^Forwarding from 127\.0\.0\.1:\([0-9]*\) .*/\1/p' "${forward_log}" | head -n 1)
}
forward_listening() {
    seen=$(tr '\n' ' ' < "${forward_log}")
    kill -0 "${forward_pid}" 2> /dev/null || fail "kubectl port-forward ended: ${seen}"
    grep -q '^Forwarding from 127.0.0.1:' "${forward_log}"
}

set_variable() {
    until_true 120 "cluster/$1 read" read_cluster "$1"
    vars=$(printf '%s' "${cluster_json}" |
        jq -c --arg n "$2" --argjson v "$3" '[.spec.topology.variables[] | select(.name != $n)] + [{name: $n, value: $v}]')
    until_true 120 "cluster/$1 patched" kubectl -n "${ns}" patch "cluster/$1" --type=merge -p "{\"spec\":{\"topology\":{\"variables\":${vars}}}}"
}
read_cluster() { cluster_json=$(kubectl -n "${ns}" get "cluster/$1" -o json); }

check_restricted_pods() {
    kubeconfig=$1
    shift
    allowed=$(kubectl --kubeconfig "${kubeconfig}" get namespaces \
        -l 'pod-security.kubernetes.io/enforce,pod-security.kubernetes.io/enforce!=restricted' -o jsonpath='{.items[*].metadata.name}')
    warnings=$(kubectl --kubeconfig "${kubeconfig}" label --dry-run=server --overwrite namespaces --all \
        pod-security.kubernetes.io/enforce=restricted 2>&1 > /dev/null)
    falling_short=$(printf '%s\n' "${warnings}" | awk -v allowed=" ${allowed} $* " '
        /^Warning: existing pods in namespace "/ { split($0, q, "\""); ns = q[2]; skip = index(allowed, " " ns " ") > 0; if (!skip) print "namespace " ns; next }
        /^Warning: / && ns != "" && !skip { sub(/^Warning: /, "  pod "); print }')
    [ -z "${falling_short}" ] || fail "pods short of Pod Security's restricted level (a namespace is labelled below it only where a pod needs more):
${falling_short}"
}

webhook_retried() {
    webhook_limit=$(($(date +%s) + ${KUBEHENGE_E2E_WEBHOOK_WAIT:-300})) webhook_pause=2
    webhook_errors=$(mktemp)
    while :; do
        webhook_status=0
        "$@" 2> "${webhook_errors}" || webhook_status=$?
        webhook_now=$(date +%s)
        if [ "${webhook_status}" -ne 0 ] && [ "${webhook_now}" -lt "${webhook_limit}" ] &&
            grep -q 'failed calling webhook' "${webhook_errors}"; then
            webhook_said=$(head -n 1 "${webhook_errors}")
            printf 'a webhook did not answer, trying again in %d s: %s\n' "${webhook_pause}" "${webhook_said}" >&2
            sleep "${webhook_pause}"
            webhook_pause=$((webhook_pause < 8 ? webhook_pause * 2 : 10))
            continue
        fi
        cat "${webhook_errors}" >&2
        rm -f "${webhook_errors}"
        return "${webhook_status}"
    done
}

controller_token() {
    kubectl -n kubehenge-system get secret kubehenge-proxmox -o jsonpath='{.data.token}' | base64 -d
}

release_mirror_variable() {
    [ -n "${KUBEHENGE_E2E_RELEASE_MIRROR:-}" ] || return 0
    printf '      - name: releaseMirror\n        value: %s\n' "${KUBEHENGE_E2E_RELEASE_MIRROR}"
}

check_release_mirror() {
    [ -n "${KUBEHENGE_E2E_RELEASE_MIRROR:-}" ] || return 0
    step "the nodes download their release from the cluster's own mirror"
    own=$(printf '%s' "${KUBEHENGE_E2E_RELEASE_MIRROR}" | jq -r .url)
    kubectl -n "$1" get "$3" -l "cluster.x-k8s.io/cluster-name=$2" -o json |
        jq -e --arg m "--mirror ${own} --mirror-ca " '[.. | strings | select(contains($m))] | length > 0' > /dev/null ||
        fail "the control plane of $2 does not download from its own release mirror ${own}"
}

# The API server refuses pods until the default service account exists, just after the namespace.
new_namespace() {
    "$1" create namespace "$2"
    until_true 60 "namespace $2's default service account" has_default_account "$1" "$2"
}
has_default_account() { "$1" -n "$2" get serviceaccount default > /dev/null 2>&1; }

class_providers() {
    kubectl -n kubehenge-system get deployment/kubehenge-controller -o json |
        jq -r --arg c "$1" '.spec.template.spec.containers[0].args[] | select(startswith("--class-providers=" + $c + "=")) | split("=")[2] | split(",")[]'
}

providers_idle() {
    namespaces=$(class_providers "$1")
    [ -n "${namespaces}" ] || fail "the controller is told of no providers for $1"
    for ns in ${namespaces}; do
        kubectl -n "${ns}" get deployments -l cluster.x-k8s.io/provider -o json |
            jq -e '.items | length > 0 and all(.spec.replicas == 0 and (.status.replicas // 0) == 0)' > /dev/null || return 1
    done
}

pod_memory() {
    pods='[]'
    nodes=$(KUBECONFIG="$1" kubectl get nodes -o jsonpath='{.items[*].metadata.name}') || return 1
    for node in ${nodes}; do
        summary=$(KUBECONFIG="$1" kubectl get --raw "/api/v1/nodes/${node}/proxy/stats/summary") || return 1
        printf '%s' "${summary}" |
            jq -r --arg n "${node}" '.node.memory | "\($n): \(.workingSetBytes / 1048576 | floor) MiB of memory in use, \(.availableBytes / 1048576 | floor) MiB available"' || return 1
        pods=$(printf '%s' "${summary}" | jq -c --argjson all "${pods}" '$all + [.pods[] | {
            ns: (if .podRef.namespace == "kube-system" and (.podRef.name | startswith("kubehenge-")) then "kube-system (Kubehenge metrics proxies)" else .podRef.namespace end),
            name: .podRef.name, bytes: (.memory.workingSetBytes // 0)}]') || return 1
    done
    printf '%s' "${pods}" | jq -r 'group_by(.ns)[] | "  \(.[0].ns): \(map(.bytes) | add / 1048576 | floor) MiB in \(length) pods"' || return 1
    printf '%s' "${pods}" | jq -r '.[] | select(.ns == "metallb-system" or (.ns == "kube-system" and (.name | startswith("kube-vip")))) |
        "    \(.name): \(.bytes / 1048576 | floor) MiB"'
}

control_plane_use() {
    nodes=$(KUBECONFIG="$1" kubectl get nodes -l node-role.kubernetes.io/control-plane -o jsonpath='{.items[*].metadata.name}') || return 1
    for node in ${nodes}; do
        summary=$(KUBECONFIG="$1" kubectl get --raw "/api/v1/nodes/${node}/proxy/stats/summary") || return 1
        printf '%s' "${summary}" |
            jq -r --arg n "${node}" --arg a "$2" '"with \($a): \($n) has \(.node.memory.workingSetBytes / 1048576 | floor) MiB of memory in use"' || return 1
    done
}

measured() {
    measured_heading=$1
    shift
    measured_limit=$(($(date +%s) + ${KUBEHENGE_E2E_MEASURE_TIMEOUT:-120}))
    while :; do
        # shellcheck disable=SC2310 # a failed reading is only a retry.
        if measured_out=$("$@" 2>&1); then
            [ -z "${measured_heading}" ] || printf '%s:\n' "${measured_heading}"
            printf '%s\n' "${measured_out}"
            return 0
        fi
        measured_now=$(date +%s)
        [ "${measured_now}" -lt "${measured_limit}" ] || break
        sleep "${KUBEHENGE_E2E_MEASURE_EVERY:-10}"
    done
    measured_why=$(printf '%s\n' "${measured_out}" | grep -v '^ *$' | tail -n 1)
    printf '%s: unavailable after %d s: %s\n' "${measured_heading:-$1}" "${KUBEHENGE_E2E_MEASURE_TIMEOUT:-120}" "${measured_why:-no output}"
}

control_plane_record() {
    while :; do
        now=$(date -u +%T)
        for node in $(KUBECONFIG="$1" kubectl --request-timeout=10s get nodes -l node-role.kubernetes.io/control-plane -o jsonpath='{.items[*].metadata.name}' 2> /dev/null); do
            KUBECONFIG="$1" kubectl --request-timeout=10s get --raw "/api/v1/nodes/${node}/proxy/stats/summary" 2> /dev/null |
                jq -r --arg t "${now}" '"\($t) \(.node.nodeName): \(.node.memory.workingSetBytes / 1048576 | floor) MiB in use; " +
                    ([.pods[].containers[] | {name, mib: ((.memory.workingSetBytes // 0) / 1048576 | floor)}] | sort_by(-.mib) | .[:5] | map("\(.name) \(.mib)") | join(", "))' || true
        done
        KUBECONFIG="$1" kubectl --request-timeout=10s get --raw /metrics 2> /dev/null |
            awk -v t="${now}" '/^process_resident_memory_bytes / { r = $2 } /^go_memstats_heap_inuse_bytes / { h = $2 } /^go_memstats_next_gc_bytes / { g = $2 }
                END { if (r) printf "%s API server: %d MiB resident, %d MiB of heap in use, next collection at %d MiB\n", t, r / 1048576, h / 1048576, g / 1048576 }' || true
        sleep 15
    done
}

pod_cpu() {
    {
        KUBECONFIG="$1" kubectl get nodes -o json &&
            KUBECONFIG="$1" kubectl get pods -A --field-selector=status.phase!=Succeeded,status.phase!=Failed -o json
    } | jq -rs '
        def milli: if . == null then 0 elif endswith("m") then .[:-1] | tonumber else tonumber * 1000 end;
        def req: (.resources.requests.cpu // .resources.limits.cpu) | milli;
        .[0] as $nodes
        | (.[1].items | map({node: .spec.nodeName, ns: .metadata.namespace, cpu: ([
            ([.spec.containers[], (.spec.initContainers[]? | select(.restartPolicy == "Always")) | req] | add),
            ([.spec.initContainers[]? | select(.restartPolicy != "Always") | req] | max // 0)
        ] | max)})) as $p
        | ($nodes.items[] | .metadata.name as $n
            | "\($n): \($p | map(select(.node == $n) | .cpu) | add // 0)m of CPU requested of \(.status.allocatable.cpu | milli)m"),
        ($p | group_by(.ns)[] | "  \(.[0].ns): \(map(.cpu) | add)m in \(length) pods")'
}

absent() {
    if out=$("$@" -o name 2>&1); then
        return 1
    fi
    case ${out} in
        *"(NotFound)"*) ;;
        *) return 1 ;;
    esac
}

flux_ready() {
    flux_instance=$(KUBECONFIG="$1" kubectl -n flux-system get fluxinstance flux -o json 2>&1) || {
        seen=$(printf '%s\n' "${flux_instance}" | tail -n 1 | cut -c1-400)
        return 1
    }
    flux_condition=$(printf '%s' "${flux_instance}" | jq -j '[.status.conditions[]? | select(.type == "Ready")][0] //
        {status: "Unknown", message: "no Ready condition yet"} | "\(.status) \(.reason // "-"): \(.message // "" | gsub("\\s+"; " "))"' |
        cut -c1-400) || return 1
    case ${flux_condition} in
        "True "*) return 0 ;;
        *) seen=${flux_condition} ;;
    esac
    return 1
}

flux_state() {
    KUBECONFIG="$1" kubectl get namespace flux-system > /dev/null 2>&1 || return 0
    printf '\nFlux:\n'
    if flux_instance=$(KUBECONFIG="$1" kubectl -n flux-system get fluxinstance flux -o json 2>&1); then
        printf '%s' "${flux_instance}" | jq -r '.status.conditions[]? | "FluxInstance \(.type)=\(.status) \(.reason // "-"): \(.message // "")"' || true
    else
        printf 'FluxInstance: %s\n' "${flux_instance}"
    fi
    KUBECONFIG="$1" kubectl -n flux-system get gitrepositories,kustomizations 2>&1 || true
    if flux_pods=$(KUBECONFIG="$1" kubectl -n flux-system get pods -o json 2>&1); then
        printf '%s' "${flux_pods}" | jq -r '.items[] |
            "\(.metadata.name) on \(.spec.nodeName // "no node"): \(.status.phase)",
            (.status.conditions[]? | select(.status != "True") | "  \(.type) \(.reason // "-"): \(.message // "")"),
            ((.status.initContainerStatuses // []) + (.status.containerStatuses // []) | .[] |
                "  \(.name): \(.state | keys[0])" +
                (.state[] | (if .reason then " " + .reason else "" end) + (if .message then " (" + .message[:200] + ")" else "" end)) +
                ", ready \(.ready), \(.restartCount) restarts" +
                (if .lastState.terminated then ", last ended \(.lastState.terminated.reason // "-") with exit \(.lastState.terminated.exitCode) at \(.lastState.terminated.finishedAt // "-")" else "" end))' || true
    else
        printf 'pods: %s\n' "${flux_pods}"
    fi
    KUBECONFIG="$1" kubectl -n flux-system get events --sort-by=.metadata.creationTimestamp 2>&1 | tail -n 40 || true
    KUBECONFIG="$1" kubectl -n flux-system logs deployment/flux-operator --tail=40 2>&1 || true
}

seaweedfs() {
    "$(dirname "$0")/../../scripts/fetch.sh" \
        "https://github.com/seaweedfs/seaweedfs/releases/download/${SEAWEEDFS_VERSION}/linux_amd64.tar.gz" "$1/seaweedfs.tar.gz"
    printf '%s  %s\n' "${SEAWEEDFS_SHA256}" "$1/seaweedfs.tar.gz" | sha256sum -c - > /dev/null ||
        fail "SeaweedFS's download does not have its SHA-256"
    tar -xzf "$1/seaweedfs.tar.gz" -C "$1" weed
}

seaweedfs_server() {
    mkdir -p "$1/s3-data"
    "$1/weed" server -dir="$1/s3-data" -ip=127.0.0.1 -ip.bind=0.0.0.0 -master.port=19333 \
        -master.volumeSizeLimitMB=64 -volume.max=100 -volume.port=18080 -filer.port=18888 \
        -s3 -s3.port="$2" -s3.config="$3" -s3.iam=false -s3.cert.file="$4" -s3.key.file="$5" > "$1/s3.log" 2>&1 &
}

seaweedfs_stop() {
    kill "$1" 2> /dev/null || return 0
    (sleep "${KUBEHENGE_E2E_S3_STOP_TIMEOUT:-30}" && kill -9 "$1") > /dev/null 2>&1 &
    stop_watchdog=$!
    wait "$1" 2> /dev/null || true
    kill "${stop_watchdog}" 2> /dev/null || true
}

seaweedfs_fatal() {
    [ -f "$1/s3.log" ] || return 1
    grep -E '^F[0-9]{4} ' "$1/s3.log" | tail -n 1 | grep .
}

seaweedfs_answers() {
    if fatal=$(seaweedfs_fatal "$1"); then
        fail "the S3 store stopped: ${fatal}"
    fi
    shift
    "$@"
}

seaweedfs_errors() {
    [ -f "$1/s3.log" ] || return 0
    echo "-- the S3 store's last errors" >&2
    grep -E '^[EF][0-9]{4} ' "$1/s3.log" | tail -n 20 >&2 || true
}

boot_logs() {
    logs_ns=$1 logs_cluster=$2
    shift 2
    logs_asked=$(printf '%s,' "$@")
    webhook_retried kubectl -n "${logs_ns}" annotate --overwrite "cluster/${logs_cluster}" "kubehenge.dev/boot-log-request=${logs_asked%,}" > /dev/null
    until_true 600 "the controller reads the boot logs of $*" boot_logs_answered
    kubectl -n "${logs_ns}" get configmap "${logs_cluster}-boot-logs" -o json | jq -c '.data | map_values(fromjson)'
}
boot_logs_answered() {
    kubectl -n "${logs_ns}" get "cluster/${logs_cluster}" -o json |
        jq -e '.metadata.annotations["kubehenge.dev/boot-log-request"] // "" | . == ""' > /dev/null
}

boot_log_shows() {
    printf '%s' "$1" | jq -e --arg m "$2" --arg s "$3" --arg re "$4" '.[$m] | (.error // "") == "" and
        any(.sections[]?; .name == $s and (.error // "") == "" and any(.lines[]?; test($re)))' > /dev/null
}

boot_log_summary() {
    printf '%s' "$1" | jq -r --arg m "$2" '.[$m] // {error: "not read"} | "boot log of \($m): \(.error // "read")",
        (.sections[]? | "--- \(.name): \(.error // "read"), \(.lines // [] | length) lines", (.lines // [] | .[-5:][] | "    " + .))' >&2
}

request() {
    jar=$1
    shift
    curl -sS --cacert "${ca}" -b "${jar}" -c "${jar}" -o "${work}/body" -w '%{http_code}' "$@" > "${work}/status"
}

post() {
    request "$1" -H 'Content-Type: application/json' -H "X-Kubehenge-CSRF: $2" -d "$4" "$3"
}
put() {
    request "$1" -X PUT -H 'Content-Type: application/json' -H "X-Kubehenge-CSRF: $2" -d "$4" "$3"
}
delete() {
    if [ $# -ge 4 ]; then
        request "$1" -X DELETE -H 'Content-Type: application/json' -H "X-Kubehenge-CSRF: $2" -d "$4" "$3"
    else
        request "$1" -X DELETE -H "X-Kubehenge-CSRF: $2" "$3"
    fi
}

expect() {
    want=$1 what=$2
    shift 2
    "$@"
    got=$(cat "${work}/status")
    [ "${got}" = "${want}" ] || fail_with_body "${what}: ${got} instead of ${want}"
}

fail_with_body() {
    body=$(head -c 500 "${work}/body")
    fail "$1: ${body}"
}

body_is() {
    jq -e "$1" "${work}/body" > /dev/null || fail_with_body "$2"
}

body_has() {
    message=$1
    shift
    jq -e "$@" "${work}/body" > /dev/null || fail_with_body "${message}"
}

answers() {
    curl -sS -o /dev/null --cacert "${ca}" "${ui}/api/realms" 2> /dev/null
}

sign_in() {
    body=$(jq -n --arg u "$2" --arg p "${password}" '{username: $u, password: $p}')
    expect 200 "signing in as $2" request "$1" -H 'Content-Type: application/json' -d "${body}" "${ui}/api/session"
    csrf=$(jq -r .csrf "${work}/body")
}

setup_status() {
    expect 200 "the setup's status" request "${work}/admin.jar" "${ui}/api/setup"
}

job_ended() {
    setup_status
    jq -e '.job.state != "running"' "${work}/body" > /dev/null
}

job_was() {
    if ! jq -e --arg k "$1" --arg s "$2" --argjson r "$3" '.job.kind == $k and .job.state == $s and .ready == $r' "${work}/body" > /dev/null; then
        jq -r '"kind \(.job.kind), state \(.job.state), ready \(.ready): \(.job.error // "")", (.job.log // [] | .[])' "${work}/body" >&2
        fail "the $1 job did not end $2 with the management cluster ready: $3"
    fi
}

ready_again() {
    setup_status
    jq -e .ready "${work}/body" > /dev/null
}

install_appliance() {
    installer=$1 archive=$2
    # shellcheck disable=SC2310 # its status is install.sh's, which the if reports.
    if ! with_install_flags "${archive}" sh "${installer}" < /dev/null > "${work}/install.log" 2>&1; then
        cat "${work}/install.log" >&2
        fail "install.sh failed"
    fi
    grep -qF "Kubehenge is running in container ${ctid}: ${ui}/" "${work}/install.log" ||
        fail "install.sh did not name the appliance's address"
}

with_install_flags() {
    sum=$(sha256sum "$1" | cut -d ' ' -f 1)
    set -- "$@" --ctid "${ctid}" --ip "${address}" --gateway "${KUBEHENGE_E2E_GATEWAY}" --dns "${KUBEHENGE_E2E_DNS}" \
        --bridge "${KUBEHENGE_E2E_BRIDGE:-vmbr0}" --hostname kubehenge-e2e --release "$1" --sha256 "${sum}" --no-pve-entry
    [ -z "${KUBEHENGE_E2E_STORAGE:-}" ] || set -- "$@" --storage "${KUBEHENGE_E2E_STORAGE}"
    shift
    "$@"
}

upgrade() {
    sum=$(sha256sum "$1" | cut -d ' ' -f 1)
    upgraded=0
    sh "${install}" --upgrade --ctid "${ctid}" --release "$1" --sha256 "${sum}" < /dev/null > "${work}/upgrade.log" 2>&1 || upgraded=$?
}

upgrade_refused() {
    upgrade "$1"
    if [ "${upgraded}" -eq 0 ] || ! grep -q "$2" "${work}/upgrade.log"; then
        cat "${work}/upgrade.log" >&2
        fail "install.sh --upgrade to $1 did not stop with: $2"
    fi
}

version_of() { tar -xzOf "$1" ./share/kubehenge/VERSION; }

runs() {
    installed=$(pct exec "${ctid}" -- cat /usr/local/share/kubehenge/VERSION)
    [ "${installed}" = "$1" ] || fail "the appliance runs ${installed} instead of $1"
    until_true 120 "the interface to answer" answers
}

list() {
    filter=$1
    shift
    pvesh get "$@" --output-format json < /dev/null > "${work}/answer"
    jq -r "${filter}" "${work}/answer"
}

inventory() {
    node=$(hostname)
    list '.[] | select(.active == 1) | .storage' "/nodes/${node}/storage" --enabled 1 > "${work}/storages"
    {
        list '.[] | "guest \(.vmid) \(.name // "")"' /cluster/resources --type vm
        list '.[] | "pool \(.poolid)"' /pools
        list '.[] | "user \(.userid) \(.tokens // [] | map(.tokenid) | sort | join(","))"' /access/users --full 1
        list '.[] | "group \(.groupid)"' /access/groups
        list '.[] | "role \(.roleid)"' /access/roles
        list '.[] | "acl \(.path) \(.type) \(.ugid) \(.roleid)"' /access/acl
        list '.[] | "ha resource \(.sid)"' /cluster/ha/resources
        list '.[] | "ha rule \(.rule)"' /cluster/ha/rules
        while read -r storage; do
            list '.[] | select(.content != "vztmpl") | "volume \(.volid)"' "/nodes/${node}/storage/${storage}/content"
        done < "${work}/storages"
    } > "${work}/inventory"
    sort "${work}/inventory"
}

delete_backups() {
    node=$(hostname)
    list '.[] | select(.active == 1) | .storage' "/nodes/${node}/storage" --enabled 1 --content backup > "${work}/backup-storages"
    while read -r storage; do
        list '.[] | .volid' "/nodes/${node}/storage/${storage}/content" --content backup --vmid "$1" > "${work}/backups"
        while read -r volume; do
            pvesm free "${volume}" < /dev/null
        done < "${work}/backups"
    done < "${work}/backup-storages"
}

management_credentials() {
    asked='{"name": "kubeconfig"}'
    expect 200 "the management cluster's admin kubeconfig" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/setup/credential" "${asked}"
    cp "${work}/body" "${work}/management.kubeconfig"
    kubeconfig_field certificate-authority-data | base64 -d > "${work}/management-ca.crt"
    kubeconfig_field client-certificate-data | base64 -d > "${work}/management.crt"
    kubeconfig_field client-key-data | base64 -d > "${work}/management.key"
    management_api=$(kubeconfig_field server)
}
keep_management_credentials() {
    [ -n "${KUBEHENGE_E2E_KEEP:-}" ] || return 0
    (umask 077 && mkdir -p "${KUBEHENGE_E2E_KEEP}")
    for name in kubeconfig talosconfig; do
        asked=$(jq -nc --arg p "${passphrase}" --arg n "${name}" '{name: $n, passphrase: $p}')
        kept=${KUBEHENGE_E2E_KEEP}/${name}
        kept_status=$(umask 077 && curl -sS --cacert "${ca}" -b "${work}/admin.jar" -c "${work}/admin.jar" -o "${kept}" -w '%{http_code}' \
            -H 'Content-Type: application/json' -H "X-Kubehenge-CSRF: ${admin_csrf}" -d "${asked}" "${ui}/api/setup/credential" || true)
        [ "${kept_status}" = 200 ] || rm -f "${kept}"
    done
}
kubeconfig_field() {
    sed -n "s/^ *$1: *//p" "${2:-${work}/management.kubeconfig}" | head -n 1
}

management_get() {
    curl -sS --cacert "${work}/management-ca.crt" --cert "${work}/management.crt" --key "${work}/management.key" "${management_api}$1"
}

stuck_state() {
    [ -n "${management_api:-}" ] || return 0
    echo "-- the management cluster's pods that are not running, or are being deleted" >&2
    management_get '/api/v1/pods' | jq -r '.items[]
        | select((.status.phase != "Running" and .status.phase != "Succeeded") or .metadata.deletionTimestamp != null)
        | "\(.metadata.namespace)/\(.metadata.name) on \(.spec.nodeName // "-"): \(.status.phase)"
          + (if .metadata.deletionTimestamp then ", deleted at \(.metadata.deletionTimestamp)" else "" end)
          + "\n  conditions: \([.status.conditions[]? | select(.status != "True") | "\(.type) \(.reason // "") \(.message // "")"] | join("; "))"
          + "\n  containers: \([.status.containerStatuses[]? | "\(.name) \(.state | keys[0]) \(.state[] | .reason // "")"] | join("; "))"' >&2 || true
    management_get '/api/v1/events' | jq -r '.items[] | select(.involvedObject.kind == "Pod" and .type != "Normal")
        | "\(.lastTimestamp // .eventTime) \(.involvedObject.namespace)/\(.involvedObject.name) \(.reason): \(.message)"' >&2 || true
    echo "-- the pods and endpoints in kubehenge-system, which the interface reaches through the API server" >&2
    management_get '/api/v1/namespaces/kubehenge-system/pods' | jq -r '.items[]
        | "\(.metadata.name) \(.status.podIP // "-") on \(.spec.nodeName // "-"): \(.status.phase), started \(.status.startTime // "-"), restarts \([.status.containerStatuses[]?.restartCount] | add // 0)"
          + (if .metadata.deletionTimestamp then ", deleted at \(.metadata.deletionTimestamp)" else "" end)' >&2 || true
    management_get '/apis/discovery.k8s.io/v1/namespaces/kubehenge-system/endpointslices' | jq -r '.items[]
        | "\(.metadata.labels["kubernetes.io/service-name"]): \([.endpoints[]? | "\(.addresses[0]) ready=\(.conditions.ready) \(.targetRef.name // "")"] | join("; "))"' >&2 || true
    echo "-- the management cluster's namespaces held in Terminating" >&2
    management_get '/api/v1/namespaces' | jq -r '.items[] | select(.status.phase == "Terminating")
        | "\(.metadata.name), deleted at \(.metadata.deletionTimestamp)\n"
          + ([.status.conditions[]? | select(.status == "True") | "  \(.type): \(.message)"] | join("\n"))' >&2 || true
}

own_registry=
if [ -n "${KUBEHENGE_E2E_REGISTRY:-}" ]; then
    own_registry=$(printf '      - name: registryMirrors\n        value: [{registry: ghcr.io, endpoints: ["http://%s"]}]\n' "${KUBEHENGE_E2E_REGISTRY}")
fi

#!/bin/sh
# shellcheck disable=SC2154 # the cluster's variables are workload-cluster.sh's, which sources this.

# What scheduled compliance reports rest on, answered on a real cluster. A claim that does not hold
# is reported and the proof goes on. Only a proof that could not run fails the test.

proof_ns=kubehenge-compliance
proof_dir=${KUBEHENGE_E2E_PROOF_DIR:-${TMPDIR:-/tmp}/compliance}
proof_unrun=''

proof_line() { printf 'PROOF %s %s: %s %s\n' "$1" "$2" "$3" "$4"; }
proof_unrun() {
    printf 'PROOF %s could not run: %s\n' "$1" "$2" >&2
    proof_unrun="${proof_unrun} $1"
}
proof_verdict() { if [ -z "$1" ]; then echo holds; else echo fails; fi; }

# $1 job, $2 true for the control plane, $3 targets, $4 the journalctl stand-in (true, false).
proof_job() {
    proof_image=${kube_bench_image} proof_config=/opt/kube-bench/cfg proof_benchmark=cis-2.0
    case ${distribution} in
        rke2 | k3s)
            proof_image=${security_scan_image} proof_config=/etc/kube-bench/cfg proof_benchmark=${distribution}-cis-2.0
            ;;
        *) ;;
    esac
    # shellcheck disable=SC2016 # expanded in the pod.
    proof_script='kube-bench "$@"; status=$?
echo "E2E memory $(cat /sys/fs/cgroup/memory.peak)"
echo "E2E cpu $(sed -n "s/^usage_usec //p" /sys/fs/cgroup/cpu.stat)"
exit "$status"'
    cis_job "$1" "$2" "$3" | wl create --dry-run=client -o json -f - | jq \
        --arg ns "${proof_ns}" --arg image "${proof_image}" --arg script "${proof_script}" \
        --arg benchmark "${proof_benchmark}" --arg targets "$3" --arg config "${proof_config}" \
        --arg paths "${proof_talos_paths:-}" --argjson shim "$4" --argjson mounted "${proof_mounted:-false}" '
        .metadata.namespace = $ns | .spec.activeDeadlineSeconds = 1800
        | .spec.template.spec |= (.automountServiceAccountToken = false
            | .containers[0] |= (.image = $image
                | .command = ["sh", "-c", (if $shim then "PATH=/opt/e2e-bin:$PATH\n" else "" end) + $script, "sh",
                    "run", "--benchmark", $benchmark, "--targets", $targets, "--config-dir", $config, "--json",
                    "--v=3", "--logtostderr=true"]
                | .resources = {requests: {cpu: "0", memory: "0"}, limits: {cpu: "500m", memory: "512Mi"}}
                | if $mounted then . else .volumeMounts |= map(select(.name != "config" and .name != "benchmark")) end)
            | if $mounted then . else .volumes |= map(select(.name != "config" and .name != "benchmark")) end)
        | if $paths == "" then . else
            ($paths | split(" ") | to_entries) as $p
            | .spec.template.spec.volumes = [$p[] | {name: "host-\(.key)", hostPath: {path: .value, type: "Directory"}}]
            | .spec.template.spec.containers[0].volumeMounts = [$p[]
                | {name: "host-\(.key)", readOnly: true,
                    mountPath: (if .value == "/usr/bin" then "/usr/local/mount-from-host/bin" else .value end)}]
          end
        | if $shim then
            .spec.template.spec.volumes += [{name: "shim", configMap: {name: "journalctl", defaultMode: 493}}]
            | .spec.template.spec.containers[0].volumeMounts += [{name: "shim", mountPath: "/opt/e2e-bin"}]
          else . end'
}

proof_ended() {
    proof_state=$(wl -n "${proof_ns}" get "job/$1" -o json |
        jq -r '[.status.conditions[]? | select(.status == "True" and (.type == "Complete" or .type == "Failed")) | .type][0] // ""') || return 1
    [ -n "${proof_state}" ]
}

# Runs the job file $1.json and leaves its log in $1.log and kube-bench's report in $1.report.
proof_run() {
    wl -n "${proof_ns}" delete job "$1" --ignore-not-found --cascade=foreground --wait > /dev/null
    wl apply -f "${work}/$1.json" > /dev/null || return 1
    proof_limit=$(($(date +%s) + 1900))
    # shellcheck disable=SC2310 # a job still running is a no, polled.
    until proof_ended "$1"; do
        [ "$(date +%s)" -lt "${proof_limit}" ] || break
        sleep 10
    done
    wl -n "${proof_ns}" logs "job/$1" > "${work}/$1.log" 2>&1 || true
    if [ "${proof_state:-}" != Complete ] || ! grep '^{"Controls"' "${work}/$1.log" | tail -n 1 > "${work}/$1.report" ||
        [ ! -s "${work}/$1.report" ]; then
        wl -n "${proof_ns}" describe "job/$1" >&2 || true
        wl -n "${proof_ns}" describe pods -l "job-name=$1" >&2 || true
        wl -n "${proof_ns}" get events --sort-by=.lastTimestamp >&2 || true
        tail -n 30 "${work}/$1.log" >&2
        return 1
    fi
}

# Both roles' jobs, named $1-control-plane and $1-worker, with the stand-in as $2 says.
proof_both() {
    proof_job "$1-control-plane" true master,controlplane,etcd,node "$2" > "${work}/$1-control-plane.json"
    proof_job "$1-worker" false node "$2" > "${work}/$1-worker.json"
    proof_run "$1-control-plane" && proof_run "$1-worker"
}

proof_results() { jq -c '.Controls[].tests[].results[]' "$@"; }
proof_statuses() { proof_results "$1" | jq -r '"\(.test_number) \(.status)"' | sort; }
proof_list() { tr '\n' ' ' | sed 's/ *$//'; }
proof_usage() {
    wl -n "${proof_ns}" get "job/$1" -o json |
        jq -r '"\((.status.completionTime | fromdate) - (.status.startTime | fromdate)) s"' | tr -d '\n'
    awk '$1 == "E2E" && $2 == "memory" { m = $3 / 1048576 } $1 == "E2E" && $2 == "cpu" { c = $3 / 1000000 }
        END { printf ", %.0f CPU-seconds, %.0f MiB at most", c, m }' "${work}/$1.log"
}

proof_image_holds_benchmark() {
    for role in control-plane worker; do
        control=true targets=master,controlplane,etcd,node
        [ "${role}" = control-plane ] || control=false targets=node
        cis_job "mounted-${role}" "${control}" "${targets}" | wl create --dry-run=client -o json -f - |
            jq --arg ns "${proof_ns}" '.metadata.namespace = $ns
                | .spec.template.spec.containers[0].command += ["--v=3", "--logtostderr=true"]' > "${work}/mounted-${role}.json"
        # shellcheck disable=SC2310 # a job that gives no report is the proof not running.
        proof_run "mounted-${role}" || {
            proof_unrun 1 "the job with the downloaded files gave no report on the ${role}"
            return
        }
        proof_statuses "${work}/mounted-${role}.report" > "${work}/mounted.txt"
        proof_statuses "${work}/run-${role}.report" > "${work}/image.txt"
        differ=$(diff "${work}/mounted.txt" "${work}/image.txt" | proof_list) || true
        proof_line 1 "the image's cis-2.0 answers as the downloaded one on the ${role}" "$(proof_verdict "${differ}")" \
            "$(wc -l < "${work}/image.txt") checks, differing: ${differ:-none}"
    done
}

proof_talos() {
    for role in control-plane worker; do
        report=${work}/run-${role}.report
        [ "${proof_clean}" = false ] || proof_results "${report}" | jq -r --arg r "${role}" \
            '"talos \($r) \(.test_number) \(.status): \(.actual_value // "" | gsub("\\s+"; " ") | .[:200])"'
        total=$(proof_results "${report}" | wc -l)
        answered=$(proof_results "${report}" |
            jq -c 'select((.status == "PASS" or .status == "FAIL") and (.actual_value // "") != "")' | wc -l)
        kubelet=$(grep -E "kubelet.*uses.*/etc/kubernetes/kubelet.yaml" "${work}/run-${role}.log" | head -n 1) || true
        short=''
        [ -n "${kubelet}" ] || short=kubelet
        [ $((answered * 3)) -ge "${total}" ] || short="${short} third"
        proof_line 2 "Talos answers a third and reads kubelet.yaml on the ${role}, CIS ${cis}" "$(proof_verdict "${short}")" \
            "${answered} of ${total} answered, admitted as spc_t, missing directories: ${proof_talos_missing:-none}, log: ${kubelet:-no line names kubelet.yaml}"
    done
}

proof_talos_mounts() {
    proof_talos_paths='' proof_talos_missing=''
    for path in /var/lib /etc/kubernetes /etc/cni/net.d /opt/cni/bin /system/secrets /usr/bin; do
        absent=''
        for address in $(talos_addresses); do
            talos_api "${address}" list "${path}" > /dev/null 2>&1 || absent="${absent} ${address}"
        done
        if [ -z "${absent}" ]; then
            proof_talos_paths="${proof_talos_paths}${proof_talos_paths:+ }${path}"
        else
            proof_talos_missing="${proof_talos_missing}${proof_talos_missing:+ }${path}"
        fi
    done
}

proof_hardening_off() {
    for role in control-plane worker; do
        report=${work}/run-${role}.report
        [ "${proof_clean}" = false ] || proof_results "${report}" | jq -r --arg r "${role}" \
            'select(.status == "FAIL") | "\($r) fails \(.test_number) \(.test_desc), found: \(.actual_value // "" | gsub("\\s+"; " ") | .[:300])"'
        failed=$(proof_results "${report}" | jq -r 'select(.status == "FAIL") | .test_number' | proof_list)
        unread=$(proof_results "${report}" | jq -r 'select(.status == "FAIL" and (.actual_value // "") == "") | .test_number' | proof_list)
        proof_line 4 "every failure with hardening off shows what was found on the ${role}" "$(proof_verdict "${unread}")" \
            "failed: ${failed:-none}, with no value: ${unread:-none}"
    done
}

# Looks in the raw reports for every private key, token and password of the cluster's Secrets.
proof_search() {
    python3 -I - "${work}/secrets.json" "$@" << 'EOF'
import base64, json, re, sys

wanted = {}
for secret in json.load(open(sys.argv[1])):
    at, value = secret["at"], secret["value"]
    text = base64.b64decode(value).decode("utf-8", "replace").strip()
    if "\n" not in text and len(text) >= 16:
        wanted[text] = wanted[value] = at
    for block in re.findall(r"PRIVATE KEY-----\n(.*?)-----END", text, re.S):
        wanted.update({line: at for line in block.split() if len(line) >= 40})
    pattern = r"(?:client-key-data|\bkey|token|secret|password)\s*:\s*[\"']?([A-Za-z0-9+=][A-Za-z0-9+/=._-]{15,})"
    wanted.update({found: at for found in re.findall(pattern, text) if any(c.isdigit() for c in found)})
reports = "".join(open(path).read() for path in sys.argv[2:])
hits = {at for value, at in wanted.items() if value in reports}
if "PRIVATE KEY-----" in reports:
    hits.add("a-private-key")
print(len(wanted), ",".join(sorted(hits)) or "none")
EOF
}

# Reports are kept, and their values printed, only where no secret was found in them.
proof_keep() {
    found=$(proof_search "$1") || return 1
    [ "${found% *}" != 0 ] && [ "${found#* }" = none ] || return 1
    mkdir -p "${proof_dir}"
    cp "$1" "${proof_dir}/$2.json"
}

proof_secrets_and_size() {
    kubectl -n "${ns}" get secrets -o json |
        jq --arg n "${name}" '[.items[] | select(.metadata.name | startswith($n)) | .metadata.name as $s
            | .data // {} | to_entries[] | {at: "\($s)/\(.key)", value}]' > "${work}/secrets.json"
    found=$(proof_search "${work}/run-control-plane.report" "${work}/run-worker.report")
    searched=${found% *} hits=${found#* }
    if [ "${searched}" = 0 ]; then
        proof_unrun 7 "no secret of the cluster to search for"
        return
    fi
    short=''
    [ "${hits}" = none ] || short=secret
    proof_line 7 "the values hold no secret" "$(proof_verdict "${short}")" "${searched} secrets searched for, found: ${hits}"
    if [ -z "${short}" ]; then
        proof_clean=true
        for role in control-plane worker; do
            proof_keep "${work}/run-${role}.report" "${distribution}-${cni}-cis-${cis}-${role}"
        done
    fi
    for role in control-plane worker; do
        proof_results "${work}/run-${role}.report" | jq -c '{test_number, status, actual_value}' > "${work}/values-${role}.json"
    done
    # 50 nodes' values, unmerged: 3 control planes and 47 workers.
    bytes=$({
        for _ in $(seq 3); do cat "${work}/values-control-plane.json"; done
        for _ in $(seq 47); do cat "${work}/values-worker.json"; done
    } | gzip -9 | wc -c)
    short=''
    [ "${bytes}" -lt 524288 ] || short=size
    proof_line 7 "a 50-node report's values pack under half of a ConfigMap's 1 MiB" "$(proof_verdict "${short}")" "$((bytes)) bytes"
}

proof_admits() { wl -n "${proof_ns}" create --dry-run=server -f "${work}/probe.json" 2>&1; }
proof_admitted() { seen=$(proof_admits); }
proof_refused() {
    # shellcheck disable=SC2310 # admitted is a retry until the policies are in place.
    seen=$(proof_admits) && return 1
    case ${seen} in
        *kyverno*) ;;
        *) return 1 ;;
    esac
}
proof_kyverno_ready() {
    seen=$(wl -n kyverno get deployment -o name) && [ -n "${seen}" ] || return 1
    for deployment in ${seen}; do
        wl -n kyverno rollout status "${deployment}" --timeout=5s > /dev/null 2>&1 || return 1
    done
}

proof_fill_nodes() {
    new_namespace wl e2e-fill
    wl get nodes -o json > "${work}/nodes.json"
    wl get pods -A -o json > "${work}/pods.json"
    python3 -I - "${work}/nodes.json" "${work}/pods.json" "${agnhost}" << 'EOF' > "${work}/fill.json"
import json, math, sys

UNITS = {"m": 0.001, "k": 1e3, "M": 1e6, "G": 1e9, "Ki": 2**10, "Mi": 2**20, "Gi": 2**30}


def amount(value):
    unit = value.lstrip("0123456789.")
    return float(value[: len(value) - len(unit)]) * UNITS.get(unit, 1)


def requested(pod, resource):
    spec = pod["spec"]
    of = lambda c: amount(c.get("resources", {}).get("requests", {}).get(resource, "0"))
    init = spec.get("initContainers", [])
    sidecars = sum(of(c) for c in init if c.get("restartPolicy") == "Always")
    running = sum(of(c) for c in spec["containers"]) + sidecars
    return max([running] + [of(c) for c in init]) + amount(spec.get("overhead", {}).get(resource, "0"))


nodes, pods = (json.load(open(p))["items"] for p in sys.argv[1:3])
fill = []
for node in nodes:
    name = node["metadata"]["name"]
    on = [p for p in pods if p["spec"].get("nodeName") == name and p["status"]["phase"] not in ("Succeeded", "Failed")]
    free = {r: amount(node["status"]["allocatable"][r]) - sum(requested(p, r) for p in on) for r in ("cpu", "memory")}
    context = {"allowPrivilegeEscalation": False, "capabilities": {"drop": ["ALL"]}, "runAsNonRoot": True,
               "runAsUser": 65532, "seccompProfile": {"type": "RuntimeDefault"}}
    requests = {"cpu": f"{max(0, math.floor(free['cpu'] * 1000))}m", "memory": str(max(0, math.floor(free["memory"])))}
    fill.append({"apiVersion": "v1", "kind": "Pod", "metadata": {"name": f"fill-{len(fill)}", "namespace": "e2e-fill"},
                 "spec": {"nodeName": name, "containers": [{"name": "fill", "image": sys.argv[3], "args": ["pause"],
                          "resources": {"requests": requests}, "securityContext": context}]}})
print(json.dumps({"apiVersion": "v1", "kind": "List", "items": fill}))
EOF
    wl apply -f "${work}/fill.json" > /dev/null && wl -n e2e-fill wait --for=condition=Ready pod --all --timeout=5m > /dev/null
}

proof_exclude() {
    wl get validatingpolicies.policies.kyverno.io -o json | jq --arg ns "${proof_ns}" '
        .items |= map(del(.status, .metadata.managedFields) | .spec |= walk(
            if type == "array" and index("kube-system") != null then . + [$ns]
            elif type == "string" then gsub("(?<q>[\\x27\"])kube-system[\\x27\"]"; "\(.q)kube-system\(.q), \(.q)\($ns)\(.q)")
            else . end))' |
        wl replace -f - > /dev/null
}

proof_let_in() {
    set_variable podSecurity '{"admission":"restricted","kyverno":"restricted"}'
    until_true 900 "every Kyverno Deployment ready" proof_kyverno_ready
    proof_job probe true node false | jq --arg ns "${proof_ns}" \
        '{apiVersion: "v1", kind: "Pod", metadata: {name: "probe", namespace: $ns}, spec: .spec.template.spec}' > "${work}/probe.json"
    until_true 600 "Kyverno's policies refuse the job's pod" proof_refused
    echo "Without an exclusion: ${seen}"
    # What the product's exclusion does: the namespace joins those the policies already leave alone.
    until_true 300 "the job's namespace excluded from the policies" proof_exclude
    tries=0
    # shellcheck disable=SC2310 # its answer is the claim.
    until proof_admitted; do
        tries=$((tries + 1))
        [ "${tries}" -lt 18 ] || break
        sleep 10
    done
    # shellcheck disable=SC2310 # as above.
    if ! proof_admitted; then
        proof_line 5 "the job is let in under Kyverno restricted" fails "${seen}"
        return
    fi
    # shellcheck disable=SC2310 # a node that cannot be filled is the proof not running.
    proof_fill_nodes || {
        proof_unrun 5 "the nodes' remaining requests could not be taken"
        return
    }
    asked=$(jq -r '[.items[].spec | "\(.nodeName) \(.containers[0].resources.requests | "\(.cpu) \(.memory) B")"] | join(", ")' "${work}/fill.json")
    short=''
    # shellcheck disable=SC2310 # its answer is the claim.
    proof_both full "${proof_shim}" || short=job
    proof_line 5 "the job runs under Kyverno restricted and CIS hardening on full nodes" "$(proof_verdict "${short}")" \
        "filled with ${asked}, job ${proof_state:-not ended}"
    wl delete namespace e2e-fill --wait --timeout=5m > /dev/null
}

proof_startup_gone() {
    for machine in ${control_planes} ${workers}; do
        left=$(on_machines "${machine}" 'journalctl --rotate >/dev/null 2>&1; journalctl --vacuum-time=1s >/dev/null 2>&1; journalctl -m -u k3s -u k3s-agent | grep -c "Running kube"; true') || left=unknown
        [ "$(printf '%s' "${left}" | tr -d '[:space:]')" = 0 ] || {
            proof_unrun 3 "${machine}'s journal still holds k3s's start-up lines: ${left}"
            return 1
        }
    done
}

proof_old_journal() {
    # shellcheck disable=SC2310 # reported by the function.
    proof_startup_gone || return 0
    # shellcheck disable=SC2310 # its failure is the proof not running.
    proof_both gone true || {
        proof_unrun 3 "no report without the start-up line"
        return
    }
    for role in control-plane worker; do
        # shellcheck disable=SC2310 # a report with a secret is neither kept nor quoted.
        ! proof_keep "${work}/gone-${role}.report" "k3s-${cni}-startup-gone-${role}" ||
            proof_results "${work}/gone-${role}.report" |
            jq -r --arg r "${role}" 'select(.audit // "" | test("Running kube|Managed etcd|managed etcd"))
                | "\($r) without the start-up line: \(.test_number) \(.status), found: \(.actual_value // "" | .[:200])"'
        passed=$(proof_results "${work}/gone-${role}.report" | jq -r 'select((.audit // "" | test("Running kube|Managed etcd|managed etcd"))
            and .status == "PASS" and (.actual_value // "") != "") | .test_number')
        empty=$(proof_results "${work}/gone-${role}.report" | jq -r 'select((.audit // "" | test("Running kube"))
            and .status == "PASS" and (.actual_value // "") == "") | .test_number' | proof_list)
        others=$(printf '%s\n' "${passed}" | grep -vxE '4\.2\.[123]|1\.2\.23' | grep . | proof_list) || true
        proof_line 3 "without the start-up line only 4.2.1-3 and 1.2.23 pass with a value on the ${role}" "$(proof_verdict "${others}")" \
            "others: ${others:-none}, of the four: $(printf '%s\n' "${passed}" | proof_list), passing on nothing: ${empty:-none}"
    done
}

proof_large_journal() {
    machine=${control_planes%% *}
    # Written from k3s.service's cgroup, so that journalctl -u k3s reads it.
    # shellcheck disable=SC2016 # expanded on the node.
    on_machines "${machine}" 'set -e
[ "$(df --output=avail -B1G /var/log | tail -n 1 | tr -d " ")" -ge 8 ]
mkdir -p /etc/systemd/journald.conf.d
printf "[Journal]\nStorage=persistent\nCompress=no\nSystemMaxUse=6G\nSystemKeepFree=1G\nRateLimitIntervalSec=0\n" >/etc/systemd/journald.conf.d/zz-e2e.conf
systemctl restart systemd-journald
setsid sh -c "echo 0 >/sys/fs/cgroup/system.slice/k3s.service/cgroup.procs && base64 -w 1000 /dev/urandom | head -c 4200M | systemd-cat -t e2e-fill && touch /run/e2e-filled || touch /run/e2e-fill-failed" >/dev/null 2>&1 </dev/null &' || {
        proof_unrun 3 "${machine} cannot take a 4 GB journal"
        return
    }
    until_true 1200 "${machine}'s journal filled" proof_filled
    size=$(on_machines "${machine}" '[ -e /run/e2e-filled ] && journalctl -u k3s -t e2e-fill -n 1 -q | grep -q . && journalctl --disk-usage') || {
        proof_unrun 3 "${machine}'s journal did not take the lines"
        return
    }
    for shim in true false; do
        proof_job "large-${shim}" true master,controlplane,etcd,node "${shim}" > "${work}/large-${shim}.json"
        short=''
        # shellcheck disable=SC2310 # its answer is the claim.
        proof_run "large-${shim}" || short=job
        took=${proof_state:-not ended}
        [ -n "${short}" ] || took=$(proof_usage "large-${shim}")
        proof_line 3 "the job ends within its limits on a large journal, stand-in ${shim}" "$(proof_verdict "${short}")" "${size} ${took}"
    done
}
proof_filled() { on_machines "${machine}" '[ -e /run/e2e-filled ] || [ -e /run/e2e-fill-failed ]' > /dev/null; }

proof_proxy_gone() {
    seen=$(wl -n kube-system get pods -l k8s-app=kube-proxy -o name) && [ -z "${seen}" ]
}

# Kubehenge's clusters all run kube-proxy, so it is taken away here. This goes last.
proof_without_kube_proxy() {
    case ${distribution} in
        kubeadm | talos)
            # Not deleted: Talos would make a missing DaemonSet again.
            wl -n kube-system patch daemonset kube-proxy -p '{"spec":{"template":{"spec":{"nodeSelector":{"e2e":"none"}}}}}' > /dev/null
            until_true 600 "no kube-proxy pod" proof_proxy_gone
            ;;
        rke2)
            for machine in ${control_planes} ${workers}; do
                on_machines "${machine}" 'mv /var/lib/rancher/rke2/agent/pod-manifests/kube-proxy.yaml /root/'
            done
            until_true 600 "no kube-proxy pod" proof_proxy_gone
            ;;
        k3s)
            # k3s runs kube-proxy inside its own process, and logs it at start-up only.
            on_machines "${control_planes}" 'mkdir -p /etc/rancher/k3s/config.yaml.d && echo "disable-kube-proxy: true" >/etc/rancher/k3s/config.yaml.d/zz-e2e.yaml && systemctl restart --no-block k3s'
            on_machines "${workers}" 'systemctl restart --no-block k3s-agent'
            sleep 60
            ;;
        *) ;;
    esac
    until_true 600 "the API server is ready" wl get --raw /readyz
    wl wait --for=condition=Ready nodes --all --timeout=10m > /dev/null
    # shellcheck disable=SC2310 # its failure is the proof not running.
    proof_both noproxy "${proof_shim}" || {
        proof_unrun 8 "no report without kube-proxy"
        return
    }
    for role in control-plane worker; do
        answer=$(proof_results "${work}/noproxy-${role}.report" |
            jq -r 'select(.test_number == "4.3.1") | "\(.status), found: \(.actual_value // "" | .[:200])"')
        short=''
        case ${answer} in
            PASS*) short=passed ;;
            '') short=missing ;;
            *) ;;
        esac
        proof_line 8 "4.3.1 does not pass without kube-proxy on the ${role}" "$(proof_verdict "${short}")" "${answer:-not in the report}"
    done
}

compliance_proof() {
    step "compliance reports: what they rest on, with CIS hardening ${cis}"
    new_namespace wl "${proof_ns}"
    wl label namespace "${proof_ns}" pod-security.kubernetes.io/enforce=privileged
    proof_shim=false
    if [ "${distribution}" = k3s ]; then
        proof_shim=true
        cat > "${work}/journalctl" << 'EOF'
#!/bin/sh
# Reads the journal once for each set of arguments and answers every later check from that copy.
copy=/tmp/journal-$(printf '%s' "$*" | cksum | tr ' ' -)
if [ ! -f "$copy" ]; then
    PATH=${PATH#/opt/e2e-bin:} journalctl "$@" | grep -A1 -E 'Running |[Mm]anaged etcd' | grep -vx -e -- >"$copy.part"
    mv "$copy.part" "$copy"
fi
cat "$copy"
EOF
        wl -n "${proof_ns}" create configmap journalctl --from-file="${work}/journalctl"
    fi
    [ "${distribution}" != talos ] || proof_talos_mounts
    proof_mounted=false proof_clean=false
    [ "${distribution}" != kubeadm ] || cis_config_maps "${proof_ns}"
    # shellcheck disable=SC2310 # without its report no claim can be answered.
    proof_both run "${proof_shim}" || {
        [ "${distribution}" != talos ] ||
            proof_line 2 "Talos lets the job in with its mounts and SELinux type, CIS ${cis}" fails "job ${proof_state:-not ended}"
        [ "${distribution}" = kubeadm ] ||
            fail "the proof could not run: kube-bench gave no report, missing directories: ${proof_talos_missing:-none}"
        proof_line 1 "the image holds cis-2.0" fails "no report without the downloaded files, job ${proof_state:-not ended}"
        proof_mounted=true
        proof_both run "${proof_shim}" || fail "the proof could not run: kube-bench gave no report with the downloaded files either"
    }
    for role in control-plane worker; do
        echo "${role}: $(proof_usage "run-${role}")"
    done
    proof_secrets_and_size
    case ${distribution} in
        kubeadm) [ "${proof_mounted}" = true ] || proof_image_holds_benchmark ;;
        talos) proof_talos ;;
        *) ;;
    esac
    if [ "${cis}" = false ]; then
        proof_hardening_off
    else
        proof_let_in
        if [ "${distribution}" = k3s ]; then
            proof_old_journal
            proof_large_journal
        fi
        proof_without_kube_proxy
    fi
    [ -z "${proof_unrun}" ] || fail "proofs that could not run:${proof_unrun}"
}

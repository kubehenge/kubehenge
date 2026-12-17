#!/bin/sh
set -eu

proc=${KUBEHENGE_E2E_GUESTS_PROC:-/proc}

qemu_arg() {
    tr '\0' '\n' < "${proc}/$1/cmdline" | sed -n "/^$2\$/{n;s/,.*//;p;q;}"
}

sample() {
    now=$(date -u +%T)
    for pid in $(pgrep -x kvm || true); do
        vmid=$(qemu_arg "${pid}" -id 2> /dev/null)
        name=$(qemu_arg "${pid}" -name 2> /dev/null)
        if [ -z "${vmid}" ] || [ -z "${name}" ]; then
            continue
        fi
        ticks=$(awk '{ print $14 + $15 }' "${proc}/${pid}/stat" 2> /dev/null) || continue
        memory=$(awk '/^VmRSS:/ { r = $2 } /^VmSwap:/ { s = $2 } END { print r + 0, s + 0 }' \
            "${proc}/${pid}/status" 2> /dev/null) || continue
        # What the VM received is what its tap devices sent, in the network namespace QEMU runs in.
        # The kernel pads names to six characters, so a tap's name has no space before it.
        received=$(awk -F '[: ]+' -v tap="tap${vmid}i" '{ sub(/^ +/, "") } index($1, tap) == 1 { b += $10 } END { print b + 0 }' \
            "${proc}/${pid}/net/dev" 2> /dev/null) || continue
        # Only QEMU's owner and root may read its I/O counts.
        disk_read=$({ cat "${proc}/${pid}/io" 2> /dev/null || sudo -n cat "${proc}/${pid}/io" 2> /dev/null; } |
            awk '$1 == "read_bytes:" { print $2 }')
        cgroup=$(sed -n 's/^0:://p' "${proc}/${pid}/cgroup" 2> /dev/null || true)
        stalls=''
        for kind in cpu memory io; do
            stall=''
            [ "${cgroup:-/}" = / ] ||
                stall=$(awk '$1 == "some" { for (i = 2; i <= NF; i++) if ($i ~ /^total=/) print substr($i, 7) }' \
                    "/sys/fs/cgroup${cgroup}/${kind}.pressure" 2> /dev/null || true)
            stalls="${stalls} ${stall:--}"
        done
        printf '%s %s %s %s %s %s %s %s%s\n' "${now}" "${pid}" "${vmid}" "${name}" "${ticks}" "${memory}" "${received}" \
            "${disk_read:--}" "${stalls}"
    done
}

trim_below=${KUBEHENGE_E2E_TRIM_BELOW:-2048}
trim_every=120

trim() {
    [ "${trim_below}" -gt 0 ] || return 0
    available=$(awk '/^MemAvailable:/ { print int($2 / 1024) }' "${proc}/meminfo")
    [ "${available}" -lt "${trim_below}" ] || return 0
    now=$(date +%s)
    for pid in $(pgrep -x kvm || true); do
        vmid=$(qemu_arg "${pid}" -id 2> /dev/null)
        case ${vmid} in
            '' | *[!0-9]*) continue ;;
            *) ;;
        esac
        eval "last=\${trimmed_${vmid}:-}"
        [ -z "${last}" ] || [ $((now - last)) -ge "${trim_every}" ] || continue
        eval "trimmed_${vmid}=${now}"
        if timeout -k 5 30 docker exec kubehenge-e2e-pve qm guest exec "${vmid}" --timeout 20 -- \
            sh -c 'echo 1 > /proc/sys/vm/drop_caches' < /dev/null > /dev/null 2>&1; then
            at=$(date -u +%T)
            printf '%s %s %s\n' "${at}" "${vmid}" "${available}" >> "$1"
        fi
    done
}

balloon() {
    floors=${KUBEHENGE_E2E_BALLOON_FILE:-${RUNNER_TEMP:-/tmp}/balloon.txt}
    [ -s "${floors}" ] || return 0
    for pid in $(pgrep -x kvm || true); do
        vmid=$(qemu_arg "${pid}" -id 2> /dev/null)
        name=$(qemu_arg "${pid}" -name 2> /dev/null)
        case ${vmid} in
            '' | *[!0-9]*) continue ;;
            *) ;;
        esac
        eval "done_vm=\${ballooned_${vmid}:-}"
        [ -z "${done_vm}" ] || continue
        least=''
        while read -r pattern mib; do
            # shellcheck disable=SC2254 # the pattern is a glob on purpose.
            case ${name} in
                ${pattern}) least=${mib} && break ;;
                *) ;;
            esac
        done < "${floors}"
        [ -n "${least}" ] || continue
        if timeout -k 5 30 docker exec kubehenge-e2e-pve qm set "${vmid}" --balloon "${least}" < /dev/null > /dev/null 2>&1; then
            eval "ballooned_${vmid}=1"
            at=$(date -u +%T)
            printf '%s %s %s\n' "${at}" "${vmid}" "${least}" >> "$1"
        fi
    done
}

record() {
    while :; do
        sample
        trim "$1"
        balloon "${1%.trims}.balloons"
        sleep 15
    done
}

# A console takes one reader at a time, so each stays connected until its VM stops. The file
# beside each log holds its reader's process.
consoles() {
    mkdir -p "$1"
    while :; do
        for container in kubehenge-e2e-pve kubehenge-e2e-pve2; do
            sockets=$(timeout -k 5 20 docker exec "${container}" sh -c 'cd /var/run/qemu-server && ls -- *.serial0' \
                < /dev/null 2> /dev/null) || continue
            for socket in ${sockets}; do
                vmid=${socket%.serial0}
                log=$1/${container#kubehenge-e2e-}-${vmid}.log
                reader=$(cat "${log}.pid" 2> /dev/null) || reader=
                if [ -n "${reader}" ] && kill -0 "${reader}" 2> /dev/null; then
                    continue
                fi
                name=$(timeout -k 5 20 docker exec "${container}" qm config "${vmid}" < /dev/null 2> /dev/null |
                    sed -n 's/^name: //p') || true
                now=$(date -u +%T)
                printf '== %s %s\n' "${now}" "${name}" >> "${log}"
                docker exec "${container}" socat -u "UNIX-CONNECT:/var/run/qemu-server/${socket}" STDOUT \
                    < /dev/null 2> /dev/null | redact >> "${log}" &
                echo $! > "${log}.pid"
            done
        done
        sleep 1
    done
}

summary() {
    if [ -s "$1" ]; then
        load "$1"
    else
        echo "no VM was sampled"
    fi
    status=0
    if [ -s "$1.balloons" ]; then
        echo "guests whose balloon may take them down, with the MiB:"
        awk '{ printf "  %s: %s MiB, set at %s\n", $2, $3, $1 }' "$1.balloons"
    elif [ -s "${KUBEHENGE_E2E_BALLOON_FILE:-${RUNNER_TEMP:-/tmp}/balloon.txt}" ]; then
        echo "::error::The test named balloon floors, but no VM's name matched one, so no balloon was set."
        status=1
    fi
    if [ -s "$1.trims" ]; then
        echo "guests that dropped their page cache, with the MiB the machine had available then:"
        awk '{ n[$2]++; if (!($2 in first)) first[$2] = $1 " (" $3 ")"; last[$2] = $1 " (" $3 ")" }
            END { for (vm in n) printf "  %s: %d times, first at %s, last at %s\n", vm, n[vm], first[vm], last[vm] }' "$1.trims"
    fi
    return "${status}"
}

load() {
    hz=$(getconf CLK_TCK)
    awk -v hz="${hz}" '
        function seconds(t, p) { split(t, p, ":"); return p[1] * 3600 + p[2] * 60 + p[3] }
        {
            t = seconds($1); pid = $2; vm = $3; minute = substr($1, 1, 5)
            names[vm] = $4
            if (!(minute in seen)) { seen[minute] = 1; minutes[++n] = minute }
            mib = int(($6 + $7) / 1024); swap = int($7 / 1024)
            if (mib > top[minute, vm]) { top[minute, vm] = mib; topswap[minute, vm] = swap }
            if (mib > peak[vm]) { peak[vm] = mib; peakswap[vm] = swap; peakat[vm] = $1 }
            vms[minute, vm] = 1
            # CPU time, bytes received and read, and time stalled over the time since the same
            # process was last sampled; a count the machine did not give stays out.
            if ((pid in last) && t > lastt[pid]) {
                cpu[minute, vm] += ($5 - last[pid]) / hz
                got[minute, vm] += $8 - lastgot[pid]
                span[minute, vm] += t - lastt[pid]
                for (f = 9; f <= 12; f++)
                    if ($f ~ /^[0-9]+$/ && lastf[pid, f] ~ /^[0-9]+$/) {
                        more[minute, vm, f] += $f - lastf[pid, f]
                        morespan[minute, vm, f] += t - lastt[pid]
                    }
            }
            last[pid] = $5; lastgot[pid] = $8; lastt[pid] = t
            for (f = 9; f <= 12; f++) lastf[pid, f] = $f
        }
        # rate <minute> <vm> <field>: kB/s of bytes read, or the percent of the time some thread
        # stalled, from microseconds; -1 without counts.
        function rate(m, vm, f) {
            if (morespan[m, vm, f] <= 0) return -1
            return f == 9 ? more[m, vm, f] / morespan[m, vm, f] / 1000 : more[m, vm, f] / morespan[m, vm, f] / 10000
        }
        function shown(r, unit) { return r < 0 ? "-" : sprintf("%d%s", r, unit) }
        END {
            split("read CPU memory disk", what)
            print "VMs:"
            for (vm in names) printf "  %s %s\n", vm, names[vm]
            print "each minute: CPUs and resident MiB (swapped MiB) of all VMs, then of each VM with the kB/s it received and read from disk and the percent of the time it waited on CPU/memory/disk"
            for (i = 1; i <= n; i++) {
                m = minutes[i]; line = ""; cpus = 0; mem = 0; swapped = 0
                for (vm in names) {
                    if (!((m, vm) in vms)) continue
                    c = span[m, vm] > 0 ? cpu[m, vm] / span[m, vm] : 0
                    if (c > cpupeak[vm]) { cpupeak[vm] = c; cpupeakat[vm] = m }
                    cpus += c; mem += top[m, vm] - topswap[m, vm]; swapped += topswap[m, vm]
                    received = span[m, vm] > 0 ? got[m, vm] / span[m, vm] / 1000 : 0
                    for (f = 9; f <= 12; f++) {
                        r[f] = rate(m, vm, f)
                        if (r[f] >= 0 && (!((vm, f) in mostat) || r[f] > mostr[vm, f])) { mostr[vm, f] = r[f]; mostat[vm, f] = m }
                    }
                    line = line sprintf("  %s %.1f %d (%d) %dkB/s %s %s/%s/%s", vm, c, top[m, vm] - topswap[m, vm], topswap[m, vm], received,
                        shown(r[9], "kB/s"), shown(r[10], ""), shown(r[11], ""), shown(r[12], "%"))
                }
                printf "%s  %.1f %d (%d) |%s\n", m, cpus, mem, swapped, line
            }
            print "each VM: its busiest minute, its most memory, resident and swapped together, its fastest disk reads and its longest waits"
            for (vm in names) {
                printf "  %s: %.1f CPUs at %s; %d MiB (%d swapped) at %s", vm, cpupeak[vm], cpupeakat[vm], peak[vm], peakswap[vm], peakat[vm]
                if ((vm, 9) in mostat) printf "; %d kB/s read at %s", mostr[vm, 9], mostat[vm, 9]
                for (f = 10; f <= 12; f++)
                    if ((vm, f) in mostat) printf "; waited on %s %d%% at %s", what[f - 8], mostr[vm, f], mostat[vm, f]
                printf "\n"
            }
        }' "$1"
}

redact() {
    sed -u -E -e 's/(K10[0-9a-f]+::[a-z]+:)[^[:space:]",]+/\1<redacted>/g' \
        -e 's/((token|password|secret)"?[[:space:]]*[=:][[:space:]]*"?)[^[:space:]",}]{8,}/\1<redacted>/gI' \
        -e 's/(bearer[[:space:]]+)[^[:space:]",}]{8,}/\1<redacted>/gI'
}

# guest_script <part>: the commands that print one part of a VM's state, run there by sh as root.
# shellcheck disable=SC2016 # the guest's shell expands them.
guest_script() {
    case $1 in
        state)
            echo 'uptime; echo; free -m; echo; grep -H . /proc/pressure/*; echo
                ps -eo pid,stat,pcpu,rss,etime,comm --sort=-rss | head -n 30; echo
                ps -eo label,pid,comm | grep -v kernel_t | head -n 150; echo
                systemctl --failed --no-pager --plain
                for u in k3s k3s-agent rke2-server rke2-agent kubelet containerd; do
                    systemctl cat "$u" > /dev/null 2>&1 || continue
                    echo; systemctl show -p Id,ActiveState,SubState,Result,NRestarts,ExecMainStatus,ExecMainStartTimestamp "$u"
                done
                # Which chains the node has and what its built-in chains jump to: kube-proxy, the CNI and
                # the network policies each add their own and rewrite the tables at once.
                for save in iptables-save /var/lib/rancher/k3s/data/current/bin/aux/iptables-save; do
                    command -v "$save" > /dev/null 2>&1 || continue
                    for table in nat filter; do
                        echo; "$save" -t "$table" | grep -E "^(\*|:|-A (PREROUTING|INPUT|FORWARD|OUTPUT|POSTROUTING) )"
                    done
                    break
                done'
            ;;
        # The distribution's own services, as many lines as are left of the last hour or so.
        journal)
            echo 'journalctl --no-pager -o short-iso-precise -n 20000 -u k3s -u k3s-agent -u rke2-server \
                -u rke2-agent -u kubelet -u containerd'
            ;;
        # Every line about etcd of the server's whole journal, which would otherwise have rolled out
        # of the part above when the API stayed down for long; RKE2's and kubeadm's etcd run as static
        # pods, whose logs are below. The API server's watches report etcd's errors again, one line
        # per watch each time, so that a minute without a leader would leave only them.
        etcd-journal)
            echo 'journalctl --no-pager -o short-iso-precise -u k3s -u rke2-server |
                grep -iE "etcd|raft|learner|promote|promoted|promotion|promoting|quorum|leader|member" |
                grep -vE "watcher\.go|reflector\.go|cacher\.go" | tail -n 3000'
            ;;
        # The control plane's static pods and kube-vip as the kubelet keeps their logs on the node,
        # readable while the API is down; the previous log of every container that restarted beside
        # them; RKE2's kubelet and the containerd of RKE2 and k3s, which log to files.
        logs)
            echo 'for f in /var/log/pods/kube-system_etcd-*/*/*.log /var/log/pods/kube-system_kube-apiserver-*/*/*.log \
                    /var/log/pods/kube-system_kube-controller-manager-*/*/*.log /var/log/pods/kube-system_kube-vip-*/*/*.log; do
                    [ -f "$f" ] && { echo "== $f"; tail -n 1500 "$f"; }
                done
                for d in /var/log/pods/*/*/; do
                    [ "$(ls "$d" | wc -l)" -gt 1 ] || continue
                    f=$d$(ls "$d" | sort -n | head -n 1)
                    echo "== $f (an earlier run of the container)"; tail -n 400 "$f"
                done
                for f in /var/lib/rancher/*/agent/logs/kubelet.log /var/lib/rancher/*/agent/containerd/containerd.log; do
                    [ -f "$f" ] && { echo "== $f"; tail -n 2000 "$f"; }
                done'
            ;;
        # Every delete the API server audited, with who asked, so an object that went missing names
        # its remover. Each distribution keeps the log in its own place.
        audit)
            echo 'for f in /var/lib/rancher/rke2/server/logs/audit.log /var/lib/rancher/k3s/server/logs/audit.log \
                    /var/log/kubernetes/audit/audit.log; do
                    [ -f "$f" ] && { echo "== $f"; grep -F "\"verb\":\"delete" "$f" | tail -n 3000; }
                done'
            ;;
        kernel)
            echo 'dmesg -T 2>&1 | tail -n 1500'
            ;;
        # The bootstrap's commands as cloud-init ran them, with what each printed, and cloud-init's
        # own warnings and errors. Then the network cloud-init read from capmox's seed and the
        # NetworkManager connections it rendered, which tell a renderer's fault from the seed's.
        # Neither holds a secret, as capmox writes only addresses, routes, DNS servers and MACs.
        cloud-init)
            echo 'tail -n 3000 /var/log/cloud-init-output.log; echo
                grep -E "WARNING|ERROR|Traceback" /var/log/cloud-init.log | tail -n 300
                for f in /var/lib/cloud/instance/network-config.json /etc/NetworkManager/system-connections/* \
                    /run/NetworkManager/system-connections/*; do
                    [ -f "$f" ] && { echo; echo "== $f"; cat "$f"; }
                done'
            ;;
        # The members of this node's etcd as it sees them, its own status (leader, raft index,
        # learner, errors) and health, through etcd's gateway with the node's etcd client
        # certificate, and the metrics that tell a lost leader from a slow disk. k3s and RKE2 serve
        # the gateway on a port of its own, kubeadm's etcd on its client port; all serve metrics on
        # 2381. Nothing on a node without a certificate.
        etcd)
            echo 'set --
                for d in /var/lib/rancher/k3s/server/tls/etcd /var/lib/rancher/rke2/server/tls/etcd; do
                    [ -f "$d/client.crt" ] && set -- --cacert "$d/server-ca.crt" --cert "$d/client.crt" --key "$d/client.key" && port=2382
                done
                p=/etc/kubernetes/pki/etcd
                [ -f "$p/healthcheck-client.crt" ] && port=2379 &&
                    set -- --cacert "$p/ca.crt" --cert "$p/healthcheck-client.crt" --key "$p/healthcheck-client.key"
                [ "$#" -gt 0 ] || { echo "no etcd client certificate on this node"; exit 0; }
                for path in cluster/member/list maintenance/status; do
                    echo "== $path"; curl -sS --max-time 10 "$@" -X POST -d "{}" "https://127.0.0.1:$port/v3/$path"; echo
                done
                echo "== health"; curl -sS --max-time 10 "$@" "https://127.0.0.1:$port/health"; echo
                echo "== metrics"; curl -sS --max-time 10 http://127.0.0.1:2381/metrics |
                    grep -E "^etcd_(server_(has_leader|is_leader|is_learner|leader_changes_seen_total|heartbeat_send_failures_total|proposals_failed_total|slow_apply_total|learner_promote_)|disk_wal_fsync_duration_seconds_(count|sum)|network_peer_round_trip_time_seconds_(count|sum))"'
            ;;
        *) return 1 ;;
    esac
}

in_guest() {
    if ! result=$(docker exec kubehenge-e2e-pve qm guest exec "$1" --timeout 120 -- sh -c "$2" 2>&1); then
        printf '%s\n' "${result}"
        return 1
    fi
    # The truncation flags come beside any output, false as 0, which jq would take for true.
    printf '%s' "${result}" | jq -r '((."out-data", ."err-data") // empty | select(. != "")),
        (if [."out-truncated", ."err-truncated"] | any(. == true or . == 1)
            then "(the guest agent cut the output short)" else empty end),
        "exit code: \(.exitcode // "none, still running when the wait ended")"'
}

talos_timeout=${KUBEHENGE_E2E_TALOSCTL_TIMEOUT:-60}

talosctl_node() {
    talos_code=0
    timeout -k 10 "${talos_timeout}" talosctl --talosconfig "${talos_config}" --endpoints "${talos_address}" \
        --nodes "${talos_address}" "$@" < /dev/null > "${private}/talosctl.out" 2>&1 || talos_code=$?
}

talos() {
    talos_lines=$1
    shift
    echo "== talosctl $*"
    talosctl_node "$@"
    tail -n "${talos_lines}" "${private}/talosctl.out"
    case ${talos_code} in
        124 | 137) echo "exit code: none, cut off after ${talos_timeout} s" ;;
        *) echo "exit code: ${talos_code}" ;;
    esac
}

talos_pod_logs() {
    talos 100000 list /var/log/pods -r > "${private}/pod-list"
    if [ "${talos_code}" -ne 0 ]; then
        cat "${private}/pod-list"
        return 0
    fi
    awk '$NF ~ /\.log$/ && $1 != "==" { f = $NF; if (f !~ /^\//) f = "/var/log/pods/" f; print f }' \
        "${private}/pod-list" > "${private}/pod-logs"
    grep -E '^/var/log/pods/kube-system_kube-apiserver-[^/]+/[^/]+/[^/]+$' "${private}/pod-logs" |
        while read -r f; do talos 1500 read "${f}"; done
    awk '{ d = $0; sub(/[^\/]+$/, "", d); n = substr($0, length(d) + 1) + 0; count[d]++
            if (!(d in low) || n < low[d]) { low[d] = n; first[d] = $0 } }
        END { for (d in count) if (count[d] > 1) print first[d] }' "${private}/pod-logs" |
        while read -r f; do
            echo "== an earlier run of the container"
            talos 400 read "${f}"
        done
}

talos_part() {
    case $1 in
        state)
            cat "${private}/version" "${private}/services"
            talos 100 get machinestatus -o yaml
            for s in ${talos_services}; do talos 60 service "${s}"; done
            talos 100 memory
            talos 400 cgroups --preset memory
            for f in /proc/uptime /proc/loadavg /proc/pressure/cpu /proc/pressure/memory /proc/pressure/io; do
                talos 10 read "${f}"
            done
            talos 1000 processes
            talos 1000 containers --kubernetes
            talos 300 netstat --tcp --all --programs
            ;;
        services)
            for s in ${talos_services}; do talos 10000 logs "${s}" --tail 10000; done
            ;;
        logs) talos_pod_logs ;;
        kernel) talos 1500 dmesg ;;
        etcd)
            talos 200 etcd members
            talos 100 etcd status
            talos 100 etcd alarm list
            ;;
        *) return 1 ;;
    esac
}

talos_collect() {
    {
        echo "Talos, read through its API at ${talos_address}"
        talos 20 version
    } > "${private}/version"
    if [ "${talos_code}" -ne 0 ]; then
        {
            cat "${private}/version"
            echo "its API does not answer, so nothing more was asked of it"
        } | redact | head -c 1000000 > "$1/state.txt"
        return 0
    fi
    talos 100 services > "${private}/services"
    talos_services=$(awk '$1 != "==" && $2 ~ /^(machined|apid|trustd|containerd|cri|kubelet|etcd)$/ { printf "%s ", $2 }' \
        "${private}/talosctl.out")
    [ -n "${talos_services}" ] || talos_services='machined apid trustd containerd cri kubelet etcd '
    for part in state services logs kernel etcd; do
        if [ "${part}" = etcd ]; then
            case " ${talos_services}" in
                *" etcd "*) ;;
                *) continue ;;
            esac
        fi
        size=8000000
        [ "${part}" != state ] || size=1000000
        talos_part "${part}" 2>&1 | redact | head -c "${size}" > "$1/${part}.txt"
    done
}

kept_credentials=/root/kubehenge/management

management_credential() {
    if [ -z "${work}" ] || [ ! -f "${work}/mgmt/terraform.tfstate" ]; then
        echo "no Terraform/OpenTofu state in '${work}/mgmt'" > "$2.why"
        kept_code=0
        timeout -k 10 60 docker exec kubehenge-e2e-pve cat "${kept_credentials}/$1" < /dev/null > "$2" 2>> "$2.why" ||
            kept_code=$?
        if [ "${kept_code}" -eq 0 ] && [ -s "$2" ]; then
            rm -f "$2.why"
            return 0
        fi
        rm -f "$2"
        echo "and no ${kept_credentials}/$1 in the Proxmox VE container, exit code ${kept_code}" >> "$2.why"
        return 1
    fi
    tofu_code=0
    timeout -k 10 60 tofu -chdir="${work}/mgmt" output -raw "$1" < /dev/null > "$2" 2> "$2.why" || tofu_code=$?
    if [ "${tofu_code}" -ne 0 ]; then
        rm -f "$2"
        echo "Terraform/OpenTofu gave no $1, exit code ${tofu_code}" >> "$2.why"
        return 1
    fi
}

mgmt_kubectl() {
    timeout -k 10 60 kubectl --kubeconfig "${kubeconfig}" --request-timeout=20s "$@" < /dev/null
}

talos_machines() {
    : > "${private}/machines"
    kubeconfig=${work:+${work}/kubeconfig.yaml}
    if [ -z "${kubeconfig}" ] || [ ! -s "${kubeconfig}" ]; then
        kubeconfig=${private}/kubeconfig
        # shellcheck disable=SC2310 # its failure is why nothing is asked of the management cluster.
        if ! management_credential kubeconfig "${kubeconfig}"; then
            cp "${kubeconfig}.why" "${private}/machines.why"
            kubeconfig=''
            return 0
        fi
    fi
    # shellcheck disable=SC2310 # its failure is recorded.
    if ! mgmt_kubectl get proxmoxmachines -A -o json > "${private}/proxmoxmachines.json" 2> "${private}/machines.why"; then
        kubeconfig=''
        return 0
    fi
    jq -r '.items[] | select(.spec.virtualMachineID != null) | [.spec.virtualMachineID, .metadata.namespace,
            (.metadata.labels["cluster.x-k8s.io/cluster-name"] // "-"),
            ([.status.addresses[]? | select(.type == "InternalIP") | .address][0] // "-")] |
        map(tostring) | join(" ")' "${private}/proxmoxmachines.json" > "${private}/machines" 2> "${private}/machines.why" ||
        : > "${private}/machines"
}

cluster_talosconfig() {
    if [ -e "$3" ] || [ -e "$3.why" ]; then
        return 0
    fi
    if [ -z "${kubeconfig}" ]; then
        cp "${private}/machines.why" "$3.why"
        return 0
    fi
    # shellcheck disable=SC2310 # its failure is recorded.
    if mgmt_kubectl -n "$1" get secret "$2-talosconfig" -o jsonpath='{.data.talosconfig}' > "$3.base64" 2> "$3.why" &&
        base64 -d "$3.base64" > "$3" 2>> "$3.why" && [ -s "$3" ]; then
        rm -f "$3.why"
    else
        rm -f "$3"
        [ -s "$3.why" ] || echo "the Secret $2-talosconfig holds no talosconfig" > "$3.why"
    fi
    rm -f "$3.base64"
}

agent_address() {
    timeout -k 10 60 docker exec kubehenge-e2e-pve qm guest cmd "$1" network-get-interfaces < /dev/null 2> /dev/null |
        jq -r '[.[]? | select(.name | test("^(lo|cni|flannel|veth|cilium|lxc|kube-|vxlan|tunl|cali|docker|dummy)") | not) |
            ."ip-addresses"[]? | select(."ip-address-type" == "ipv4") | ."ip-address"][0] // empty' 2> /dev/null || true
}

talos_vm() {
    talos_config='' talos_address='' talos_why=''
    machine=$(awk -v id="$1" '$1 == id { print $2, $3, $4; exit }' "${private}/machines")
    read -r m_namespace m_cluster m_address << EOF
${machine}
EOF
    case ";$2;" in
        *";management;"*)
            talos_config=${private}/management.talosconfig
            if [ ! -e "${talos_config}" ] && [ ! -e "${talos_config}.why" ]; then
                # shellcheck disable=SC2310 # its failure is recorded.
                management_credential talosconfig "${talos_config}" || true
            fi
            ;;
        *)
            if [ -n "${m_cluster}" ] && [ "${m_cluster}" != - ]; then
                talos_config=${private}/${m_namespace}_${m_cluster}.talosconfig
                cluster_talosconfig "${m_namespace}" "${m_cluster}" "${talos_config}"
            else
                talos_config=${private}/unknown.talosconfig
                {
                    echo "no Cluster API machine of the management cluster is this VM"
                    cat "${private}/machines.why" 2> /dev/null || true
                } > "${talos_config}.why"
            fi
            case ";$2;" in
                *";talos-v"*) ;;
                *) [ -s "${talos_config}" ] || return 1 ;;
            esac
            ;;
    esac
    if [ ! -s "${talos_config}" ]; then
        talos_why="no talosconfig: $(cat "${talos_config}.why" 2> /dev/null || true)"
        return 0
    fi
    talos_address=${m_address}
    case ${talos_address} in
        '' | -) talos_address=$(agent_address "$1") ;;
        *) ;;
    esac
    [ -n "${talos_address}" ] || talos_why="neither Cluster API nor the guest agent gives its address"
}

collect() {
    out=$1 work=$2
    mkdir -p "${out}"
    private=$(mktemp -d)
    trap 'rm -rf "${private}"' EXIT
    trap 'exit 1' HUP INT TERM
    talos_machines
    docker exec kubehenge-e2e-pve qm list | awk 'NR > 1 && $3 == "running" { print $1, $2 }' |
        while read -r vmid name; do
            dir="${out}/${vmid}-${name}" && mkdir -p "${dir}"
            tags=$(timeout -k 10 60 docker exec kubehenge-e2e-pve qm config "${vmid}" < /dev/null 2> /dev/null |
                sed -n 's/^tags: //p' | tr ', ' ';;')
            # shellcheck disable=SC2310 # it returns whether the VM runs Talos.
            if talos_vm "${vmid}" "${tags}"; then
                if [ -n "${talos_why}" ]; then
                    printf 'Talos, whose guest agent runs no commands, cannot be read through its API: %s\n' \
                        "${talos_why}" | redact | head -c 1000000 > "${dir}/state.txt"
                else
                    talos_collect "${dir}"
                fi
                continue
            fi
            commands=$(guest_script state)
            in_guest "${vmid}" "${commands}" 2>&1 | redact | head -c 1000000 > "${dir}/state.txt"
            grep -q '^exit code: 0$' "${dir}/state.txt" || continue
            for part in journal etcd-journal logs audit kernel cloud-init etcd; do
                commands=$(guest_script "${part}")
                in_guest "${vmid}" "${commands}" 2>&1 | redact | head -c 8000000 > "${dir}/${part}.txt"
            done
        done
}

etcd_figures() {
    awk -v node="$1" '
        # A Go duration as etcd logs it, such as 958.16ms or 1m2.5s, in milliseconds.
        function ms(t, v) {
            if (t ~ /ms$/) { sub(/ms$/, "", t); return t + 0 }
            if (t !~ /[0-9]s$/) return 0
            v = 0
            if (t ~ /m[0-9]/) { v = substr(t, 1, index(t, "m") - 1) * 60000; t = substr(t, index(t, "m") + 1) }
            sub(/s$/, "", t)
            return v + t * 1000
        }
        function took(line) {
            if (!match(line, /"took":"[^"]*"/)) return 0
            return ms(substr(line, RSTART + 8, RLENGTH - 9))
        }
        match($0, /"ts":"[^"]*"/) { ts = substr($0, RSTART + 6, RLENGTH - 7); if (first == "") first = ts; last = ts }
        /slow fdatasync/ { t = took($0); syncs++; if (t > sync_max) sync_max = t }
        /apply request took too long/ { t = took($0); reqs++; if (t >= 1000) reqs_1s++; if (t > req_max) req_max = t }
        /etcdserver: request timed out/ { timeouts++ }
        END {
            if (first == "") { printf "%s: etcd logged nothing\n", node; exit }
            printf "%s: etcd log from %s to %s\n", node, first, last
            printf "  slow disk syncs (past 1 s): %d, longest %.1f s\n", syncs, sync_max / 1000
            printf "  slow requests (past 100 ms): %d, past 1 s: %d, longest %.1f s\n", reqs, reqs_1s, req_max / 1000
            printf "  requests timed out: %d\n", timeouts
        }' "$2"
}

etcd_latency() {
    work=$2
    private=$(mktemp -d)
    trap 'rm -rf "${private}"' EXIT
    trap 'exit 1' HUP INT TERM
    talos_config=${private}/management.talosconfig
    {
        # shellcheck disable=SC2310 # its failure is what is reported.
        if ! management_credential talosconfig "${talos_config}"; then
            echo "no management cluster to read: $(cat "${talos_config}.why" 2> /dev/null || true)"
            exit 0
        fi
        docker exec kubehenge-e2e-pve qm list < /dev/null | awk 'NR > 1 && $3 == "running" { print $1, $2 }' > "${private}/vms"
        while read -r vmid name; do
            tags=$(timeout -k 10 60 docker exec kubehenge-e2e-pve qm config "${vmid}" < /dev/null 2> /dev/null |
                sed -n 's/^tags: //p' | tr ', ' ';;')
            case ";${tags};" in
                *";backups;"*) continue ;;
                *";management;"*) ;;
                *) continue ;;
            esac
            talos_address=$(agent_address "${vmid}")
            if [ -z "${talos_address}" ]; then
                echo "${name}: its guest agent gives no address"
                continue
            fi
            talosctl_node logs etcd
            if [ "${talos_code}" -ne 0 ]; then
                echo "${name} (${talos_address}): talosctl logs etcd failed, exit code ${talos_code}"
                tail -n 3 "${private}/talosctl.out"
                continue
            fi
            etcd_figures "${name}" "${private}/talosctl.out"
        done < "${private}/vms"
    } 2>&1 | redact > "$1"
}

case ${1:-} in
    record) record "${2:?usage: $0 record <file>}.trims" > "$2" ;;
    consoles) consoles "${2:?usage: $0 consoles <directory>}" ;;
    now) sample ;;
    trim) trim "${2:?usage: $0 trim <file>}.trims" ;;
    summary) summary "${2:?usage: $0 summary <file>}" ;;
    collect) collect "${2:?usage: $0 collect <directory> [<work directory>]}" "${3:-${RUNNER_TEMP:+${RUNNER_TEMP}/e2e}}" ;;
    etcd) etcd_latency "${2:?usage: $0 etcd <file> [<work directory>]}" "${3:-${RUNNER_TEMP:+${RUNNER_TEMP}/e2e}}" ;;
    *)
        echo "usage: $0 record <file> | consoles <directory> | now | summary <file> | collect <directory> [<work directory>] | etcd <file> [<work directory>]" >&2
        exit 2
        ;;
esac

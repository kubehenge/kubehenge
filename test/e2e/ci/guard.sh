#!/bin/sh
set -eu

here=$(dirname "$0")
proc=${KUBEHENGE_E2E_GUARD_PROC:-/proc}
interval=${KUBEHENGE_E2E_GUARD_INTERVAL:-5}
report_every=${KUBEHENGE_E2E_GUARD_REPORT:-60}
talos_timeout=4
management_record=''

room_floor=1536
memory_floor=1024
memory_floor_hold=60
pressure_line=10
swap_in_line=256
stall_ceiling=50
sync_ceiling=5
disk_floor=2048
runner_memory=$((1024 * 1048576))

counter() {
    awk -v name="$1" '$1 == name { n = $2 } END { print n + 0 }' "${proc}/vmstat" 2> /dev/null || echo 0
}

sample() {
    kills_before=$1 swapins_before=$2
    shift 2
    now=$(date -u +%T)
    line="${now} $(awk '/^MemAvailable:/ { a = $2 } /^SwapFree:/ { s = $2 } /^Cached:/ { c = $2 } /^Shmem:/ { m = $2 }
        /^Zswap:/ { p = $2 } /^Zswapped:/ { z = $2; zswap = 1 }
        END { printf "available=%d cache=%d swap_free=%d", a / 1024, (c - m) / 1024, s / 1024
            if (zswap) printf " zswapped=%d zswap_pool=%d", z / 1024, p / 1024 }' "${proc}/meminfo")"
    for kind in memory io cpu; do
        [ -r "${proc}/pressure/${kind}" ] || continue
        line="${line} $(awk -v kind="${kind}" '{ for (i = 2; i <= NF; i++) {
                if ($i ~ /^avg60=/) { sub(/^avg60=/, "", $i); printf "%s%s_%s=%s", sep, kind, $1, $i; sep = " " }
                else if ($i ~ /^avg10=/) { sub(/^avg10=/, "", $i); printf "%s%s_%s10=%s", sep, kind, $1, $i; sep = " " } } }' \
            "${proc}/pressure/${kind}")"
    done
    kills=$(counter oom_kill)
    swapins=$(counter pswpin)
    line="${line} oom_kills=$((kills - kills_before)) swapped_in=$(((swapins - swapins_before) / 256))"
    for path in "$@"; do
        free=$(df -Pk "${path}" 2> /dev/null | awk 'NR == 2 { print int($4 / 1024) }')
        [ -z "${free}" ] || line="${line} free:${path}=${free}"
    done
    if [ -n "${management_record}" ] && [ -s "${management_record}" ]; then
        line="${line} $(cat "${management_record}" 2> /dev/null || true)"
    fi
    printf '%s\n' "${line}"
}

management() {
    config=$1 out=$2
    while :; do
        figures=''
        if [ -s "${config}" ]; then
            node=$(awk '/^ *nodes:/ { f = 1; next } f && /^ *- / { sub(/^ *- */, ""); print; exit } f { exit }' "${config}")
            if [ -n "${node}" ]; then
                meminfo=$(timeout -k 1 "${talos_timeout}" talosctl --talosconfig "${config}" -n "${node}" read /proc/meminfo 2> /dev/null < /dev/null || true)
                pressure=$(timeout -k 1 "${talos_timeout}" talosctl --talosconfig "${config}" -n "${node}" read /proc/pressure/memory 2> /dev/null < /dev/null || true)
                figures=$(printf '%s\n' "${meminfo}" | awk '/^MemTotal:/ { t = $2 } /^MemAvailable:/ { a = $2; seen = 1 }
                    END { if (seen && t > 0) printf "mgmt_used=%d mgmt_available=%d", (t - a) / 1024, a / 1024 }')
                if [ -n "${figures}" ]; then
                    figures="${figures}$(printf '%s\n' "${pressure}" | awk '$1 == "some" || $1 == "full" { for (i = 2; i <= NF; i++) {
                        if ($i ~ /^avg10=/) { sub(/^avg10=/, "", $i); printf " mgmt_memory_%s10=%s", $1, $i }
                        else if ($i ~ /^avg60=/) { sub(/^avg60=/, "", $i); printf " mgmt_memory_%s=%s", $1, $i } } }')"
                fi
            fi
        fi
        if [ -n "${figures}" ]; then
            printf '%s\n' "${figures}" > "${out}.part" && mv "${out}.part" "${out}"
        else
            rm -f "${out}"
        fi
        sleep "${interval}"
    done
}

crossed() {
    printf '%s\n' "$1" | awk -v room="${room_floor}" -v stall="${stall_ceiling}" -v disk="${disk_floor}" '
        { for (i = 2; i <= NF; i++) { eq = index($i, "="); v[substr($i, 1, eq - 1)] = substr($i, eq + 1) } }
        END {
            out = ""
            if (("available" in v) && ("swap_free" in v) && v["available"] + v["swap_free"] < room)
                out = out sprintf("; %d MiB of memory and swap left, under %d", v["available"] + v["swap_free"], room)
            if (("memory_full" in v) && v["memory_full"] + 0 >= stall)
                out = out sprintf("; every task waited on memory %s%% of the last minute, %d%% at most", v["memory_full"], stall)
            if (v["oom_kills"] + 0 > 0)
                out = out sprintf("; the OOM killer ended %d process%s", v["oom_kills"], v["oom_kills"] > 1 ? "es" : "")
            for (k in v)
                if (k ~ /^free:/ && v[k] + 0 < disk)
                    out = out sprintf("; %d MiB free on %s, under %d", v[k], substr(k, 6), disk)
            if (out != "") print substr(out, 3)
        }'
}

short() {
    [ -s "$1" ] || return 0
    awk -v floor="${memory_floor}" -v hold="${memory_floor_hold}" '
        function seconds(t, p) { split(t, p, ":"); return p[1] * 3600 + p[2] * 60 + p[3] }
        function close_stretch() {
            if (start != "" && last - since >= hold) {
                total += last - since; n++
                if (last - since > longest) { longest = last - since; from = start; to = end }
            }
            start = ""
        }
        {
            available = ""
            for (i = 2; i <= NF; i++) if ($i ~ /^available=/) available = substr($i, 11) + 0
            if (available == "") next
            t = seconds($1)
            # A record that runs past midnight.
            if (seen && t < prev) day += 86400
            seen = 1; prev = t; t += day
            if (available < floor) {
                if (start == "") { start = $1; since = t }
                end = $1; last = t
                if (least == "" || available < least) least = available
            } else close_stretch()
        }
        END {
            close_stretch()
            if (n > 0)
                printf "%d s with under %d MiB of memory available, swap not counted, in %d stretch%s, the longest %d s from %s to %s; %d MiB at the least\n", total, floor, n, (n > 1 ? "es" : ""), longest, from, to, least
        }' "$1"
}

strained() {
    [ -s "$1" ] || return 0
    awk -v pressure="${pressure_line}" -v swap="${swap_in_line}" '
        function seconds(t, p) { split(t, p, ":"); return p[1] * 3600 + p[2] * 60 + p[3] }
        {
            delete v
            for (i = 2; i <= NF; i++) { eq = index($i, "="); v[substr($i, 1, eq - 1)] = substr($i, eq + 1) }
            t = seconds($1)
            # A record that runs past midnight.
            if (seen && t < prev) day += 86400
            seen = 1; prev = t; t += day
            if (("memory_full10" in v) && v["memory_full10"] + 0 > full) { full = v["memory_full10"] + 0; fullat = $1 }
            if ("swapped_in" in v) {
                n++; at[n] = t; read[n] = v["swapped_in"] + 0
                if (lo == 0) lo = 1
                while (at[lo] < t - 60) lo++
                if (read[n] - read[lo] > minute) { minute = read[n] - read[lo]; minuteat = $1 }
            }
        }
        END {
            out = ""
            if (full > pressure)
                out = sprintf("every task waited on memory %.2f%% of 10 seconds at %s, past the line of %d%%", full, fullat, pressure)
            if (minute > swap)
                out = out (out == "" ? "" : "; ") sprintf("%d MiB read back from swap in the minute to %s, past the line of %d MiB", minute, minuteat, swap)
            if (out != "") print out
        }' "$1"
}

stalled() {
    [ -s "$1" ] || return 0
    awk -v ceiling="${sync_ceiling}" '
        /slow disk syncs/ && $(NF - 1) + 0 > longest { longest = $(NF - 1) + 0 }
        END { if (longest >= ceiling) printf "the disk stalled: etcd waited %.1f s for one sync\n", longest }' "$1"
}

starved() {
    stretch=$(short "$1")
    strain=$(strained "$1")
    pressure=$(printf '%s\n' "${strain}" | sed -n 's/^\(every task waited on memory[^;]*\).*/\1/p')
    why="${stretch}${stretch:+${pressure:+; }}${pressure}"
    disk=$(stalled "${2:-}")
    why="${why}${why:+${disk:+; }}${disk}"
    [ -n "${why}" ] || return 1
    printf '%s\n' "${why}"
}

report() {
    printf 'FAIL: the runner is running out of room, so the test was ended while it can still report: %s\n' "$1"
    printf 'the sample: %s\n' "$2"
    echo "the guests, most memory first: VM ID, name, resident MiB, swapped MiB"
    sh "${here}/guests.sh" now 2> /dev/null |
        awk '{ printf "%d   %s %s %d %d\n", ($6 + $7) / 1024, $3, $4, $6 / 1024, $7 / 1024 }' |
        sort -nr | sed 's/^[0-9]* //' || true
    echo "the largest other processes: PID, resident MiB, command"
    ps -eo pid=,rss=,comm= 2> /dev/null | awk '$3 != "kvm" { printf "%d   %s %d %s\n", $2, $1, $2 / 1024, $3 }' |
        sort -nr | head -n 12 | sed 's/^[0-9]* //' || true
    if [ -s "$3" ]; then
        echo "vmstat's last samples"
        sed -n '2p' "$3"
        tail -n 4 "$3"
    fi
    echo "pressure"
    for kind in memory io cpu; do
        [ ! -r "${proc}/pressure/${kind}" ] || sed "s/^/  ${kind} /" "${proc}/pressure/${kind}"
    done
    echo "the kernel on memory"
    sudo -n dmesg 2> /dev/null | grep -iE 'oom|out of memory|killed process|hung task' | tail -n 20 || true
}

stop() {
    kill -TERM "-$1" 2> /dev/null || true
    waited=0
    while kill -0 "-$1" 2> /dev/null && [ "${waited}" -lt 20 ]; do
        sleep 1
        waited=$((waited + 1))
    done
    kill -KILL "-$1" 2> /dev/null || true
}

watch() {
    pidfile=$1 record=$2 vmstat=${3:-}
    shift 2
    [ "$#" -eq 0 ] || shift
    [ "$#" -gt 0 ] || set -- /
    kills_at_start=$(counter oom_kill)
    swapins_at_start=$(counter pswpin)
    fired=''
    if [ -n "${KUBEHENGE_E2E_GUARD_TALOSCONFIG:-}" ]; then
        management_record=${record}.management
        rm -f "${management_record}"
        management "${KUBEHENGE_E2E_GUARD_TALOSCONFIG}" "${management_record}" &
        reader=$!
        trap 'kill "${reader}" 2> /dev/null || true' EXIT
        trap 'exit 0' INT TERM
    fi
    while :; do
        line=$(sample "${kills_at_start}" "${swapins_at_start}" "$@")
        printf '%s\n' "${line}" >> "${record}"
        group=$(cat "${pidfile}" 2> /dev/null || true)
        if [ -z "${fired}" ] && [ -n "${group}" ] && kill -0 "${group}" 2> /dev/null; then
            why=$(crossed "${line}")
            if [ -n "${why}" ]; then
                fired=1
                # shellcheck disable=SC2310 # the test is ended whatever the report could gather.
                report "${why}" "${line}" "${vmstat}" > "${record}.fail.part" 2>&1 || true
                mv "${record}.fail.part" "${record}.fail"
                stop "${group}"
            fi
        fi
        sleep "${interval}"
    done
}

run() {
    pidfile=$1 record=$2
    shift 2
    rm -f "${pidfile}" "${record}.fail"
    { echo 0 > "/proc/$$/oom_score_adj"; } 2> /dev/null || true
    (
        while sleep "${report_every}" > /dev/null 2>&1; do
            last=$(tail -n 1 "${record}" 2> /dev/null || true)
            [ -z "${last}" ] || printf 'runner: %s\n' "${last}"
        done
    ) &
    reporter=$!
    code=0
    # shellcheck disable=SC2016 # the session's own shell expands them.
    setsid --wait sh -c 'echo "$$" > "$0" && exec "$@"' "${pidfile}" "$@" || code=$?
    kill "${reporter}" 2> /dev/null || true
    if [ -s "${record}.fail" ]; then
        why=$(sed -n '1s/^FAIL: //p' "${record}.fail")
        printf '::error title=The runner ran out of room::%s\n' "${why}"
        cat "${record}.fail"
        [ "${code}" -ne 0 ] || code=1
    fi
    strain=$(strained "${record}")
    if [ -n "${strain}" ]; then
        level=warning
        [ "${code}" -eq 0 ] || level=error
        printf '::%s title=The guests strained the runner'\''s memory::%s\n' "${level}" "${strain}"
    fi
    stretch=$(short "${record}")
    [ -z "${stretch}" ] || printf 'memory available: %s\n' "${stretch}"
    return "${code}"
}

peaks() {
    [ -s "$1" ] || {
        echo "the guard recorded nothing"
        return 0
    }
    awk -v room="${room_floor}" -v floor="${memory_floor}" -v stall="${stall_ceiling}" -v disk="${disk_floor}" -v line="${pressure_line}" '
        {
            delete v
            for (i = 2; i <= NF; i++) { eq = index($i, "="); v[substr($i, 1, eq - 1)] = substr($i, eq + 1) }
            left = v["available"] + v["swap_free"]
            if (n == 0 || left < least) { least = left; leastat = $1; available = v["available"]; swap = v["swap_free"] }
            if (n == 0 || v["available"] + 0 < lowmem) { lowmem = v["available"] + 0; lowmemat = $1 }
            if (("cache" in v) && (cacheat == "" || v["cache"] + 0 < lowcache)) { lowcache = v["cache"] + 0; cacheat = $1 }
            for (k in v) {
                if (k ~ /_(some|full)(10)?$/ && (!(k in most) || v[k] + 0 > most[k])) { most[k] = v[k] + 0; mostat[k] = $1 }
                if (k ~ /^free:/ && (!(k in low) || v[k] + 0 < low[k])) { low[k] = v[k] + 0; lowat[k] = $1 }
            }
            kills = v["oom_kills"] + 0
            swapped = v["swapped_in"] + 0
            if (("zswapped" in v) && (zswappedat == "" || v["zswapped"] + 0 > zswapped)) { zswapped = v["zswapped"] + 0; pool = v["zswap_pool"] + 0; zswappedat = $1 }
            if (("mgmt_used" in v) && (mgmtusedat == "" || v["mgmt_used"] + 0 > mgmtused)) { mgmtused = v["mgmt_used"] + 0; mgmtusedat = $1 }
            if (("mgmt_available" in v) && (mgmtlowat == "" || v["mgmt_available"] + 0 < mgmtlow)) { mgmtlow = v["mgmt_available"] + 0; mgmtlowat = $1 }
            n++
        }
        END {
            printf "%d samples from %s to %s\n", n, first, $1
            printf "least memory and swap left: %d MiB (%d available, %d of swap) at %s; the floor is %d\n", least, available, swap, leastat, room
            printf "least memory available: %d MiB at %s; a minute under %d is reported\n", lowmem, lowmemat, floor
            if (cacheat != "") printf "least page cache: %d MiB at %s\n", lowcache, cacheat
            printf "read back from swap: %d MiB\n", swapped
            if (zswappedat != "") printf "most swap held in memory by zswap: %d MiB, compressed to %d MiB, at %s\n", zswapped, pool, zswappedat
            for (k in most) {
                name = k; where = ""
                if (name ~ /^mgmt_/) { name = substr(name, 6); where = " on the management node" }
                if (k ~ /10$/) printf "most %s pressure%s: %.2f%% of 10 seconds at %s%s\n", substr(name, 1, length(name) - 2), where, most[k], mostat[k], (k == "memory_full10" ? sprintf("; the line is %d%%", line) : "")
                else printf "most %s pressure%s: %.2f%% of a minute at %s%s\n", name, where, most[k], mostat[k], (k == "memory_full" ? sprintf("; the ceiling is %d%%", stall) : "")
            }
            if (mgmtusedat != "") printf "the management node'\''s most memory used: %d MiB at %s\n", mgmtused, mgmtusedat
            if (mgmtlowat != "") printf "the management node'\''s least memory available: %d MiB at %s\n", mgmtlow, mgmtlowat
            for (k in low) printf "least free on %s: %d MiB at %s; the floor is %d\n", substr(k, 6), low[k], lowat[k], disk
            printf "OOM kills: %d\n", kills
        }
        NR == 1 { first = $1 }' "$1"
    short "$1"
    strained "$1"
}

protect() {
    pids=''
    pid=${PPID}
    while [ "${pid:-1}" -gt 1 ]; do
        pids="${pids} ${pid}"
        pid=$(awk '$1 == "PPid:" { print $2 }' "/proc/${pid}/status" 2> /dev/null || true)
    done
    pids="${pids} $(pgrep -x 'Runner\.(Listener|Worker)|systemd-(resolve|network)' | tr '\n' ' ')"
    echo "protected from the OOM killer: PID, oom_score_adj, resident MiB, command"
    # shellcheck disable=SC2086 # one PID each.
    list=$(printf '%s\n' ${pids} | sort -un)
    for pid in ${list}; do
        sudo choom -n -1000 -p "${pid}" > /dev/null || echo "the OOM killer may still choose ${pid}"
        adj=$(cat "/proc/${pid}/oom_score_adj" 2> /dev/null || echo gone)
        awk -v pid="${pid}" -v adj="${adj}" '$1 == "Name:" { name = $2 } $1 == "VmRSS:" { rss = $2 }
            END { printf "  %s %s %d %s\n", pid, adj, rss / 1024, name }' "/proc/${pid}/status" 2> /dev/null || true
    done
    for agent in $(pgrep -x 'Runner\.(Listener|Worker)' || true); do
        sed -n 's/^0:://p' "/proc/${agent}/cgroup" 2> /dev/null || true
    done | sort -u | while read -r cgroup; do
        dir=/sys/fs/cgroup
        for part in $(printf '%s' "${cgroup}" | tr / ' '); do
            dir=${dir}/${part}
            [ -f "${dir}/memory.min" ] || continue
            have=$(cat "${dir}/memory.min")
            if [ "${have}" != max ] && [ "${have}" -lt "${runner_memory}" ]; then
                echo "${runner_memory}" | sudo tee "${dir}/memory.min" > /dev/null ||
                    echo "${dir} could not be kept from reclaim"
            fi
            have=$(cat "${dir}/memory.min")
            [ "${have}" = max ] || have="$((have / 1048576)) MiB"
            echo "kept from reclaim: ${have} of ${dir#/sys/fs/cgroup}"
        done
    done
}

usage="usage: $0 protect | watch <pid file> <record> [<vmstat record>] [<path>...] | run <pid file> <record> <command>... | peaks <record> | crossed <sample> | short <record> | strained <record> | starved <record> [<etcd report>]"
command=${1:-}
[ "$#" -eq 0 ] || shift
case ${command} in
    protect) protect ;;
    watch)
        [ "$#" -ge 2 ] || {
            echo "${usage}" >&2
            exit 2
        }
        watch "$@"
        ;;
    run)
        [ "$#" -ge 3 ] || {
            echo "${usage}" >&2
            exit 2
        }
        run "$@"
        ;;
    peaks) peaks "${1:?${usage}}" ;;
    crossed) crossed "${1:?${usage}}" ;;
    short) short "${1:?${usage}}" ;;
    strained) strained "${1:?${usage}}" ;;
    starved) starved "${1:?${usage}}" "${2:-}" ;;
    *)
        echo "${usage}" >&2
        exit 2
        ;;
esac

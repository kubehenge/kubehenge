#!/bin/sh
# Keeps a test that outgrows the machine running it an ordinary failure, with what outgrew it in the
# log and the artifacts, rather than a runner that stops answering and keeps neither:
#
#   test/e2e/ci/guard.sh protect
#       the runner's own processes, its agent's ancestors and the services its connection needs, out
#       of the OOM killer's choice, and its agent's memory out of reclaim, so that pressure ends a
#       guest, which the test reports, and never the runner
#   test/e2e/ci/guard.sh ksm
#       starts the kernel's page merging at once rather than at 80 % memory use, so that the guests'
#       identical pages are held once
#   test/e2e/ci/guard.sh watch <pid file> <record> [<vmstat record>] [<path>...]
#       every KUBEHENGE_E2E_GUARD_INTERVAL seconds (5) until stopped: the machine's memory, page
#       cache, swap and pressure, what of the swap zswap holds in memory and the free space of each
#       path's file system (/ by default) into <record>; once a sample crosses a floor while the
#       test that <pid file> names runs, its report into <record>.fail, and the test ended. With
#       KUBEHENGE_E2E_GUARD_TALOSCONFIG naming a talosconfig, each sample also holds the management
#       node's own memory, read from inside it, whenever that file is there and the node answers
#   test/e2e/ci/guard.sh run <pid file> <record> <command>...
#       the command in a session of its own, whose ID it leaves in <pid file>, then the report of the
#       watch that ended it, if one did, and the stretches the guests left the machine short of
#       memory without swap. Every KUBEHENGE_E2E_GUARD_REPORT seconds (60) while it runs, the
#       record's latest sample too: a runner that is lost uploads no artifacts, and its log up to
#       then is all that is kept
#   test/e2e/ci/guard.sh peaks <record>
#       the least room and the most pressure the record holds, beside the floors
#   test/e2e/ci/guard.sh crossed <sample>
#       the floors one line of the record crosses, as watch judges them
#   test/e2e/ci/guard.sh short <record>
#       how long the record's memory, swap not counted, stayed under memory_floor, if a minute or more
#   test/e2e/ci/guard.sh strained <record>
#       where the record's memory pressure or its reads back from swap passed their lines, if they did
#
# The floors leave the machine room to stop the test, collect from the guests and upload the
# artifacts, and lie well past what the tests take when they pass. A record's swapped_in, the MiB
# read back from swap since the watch began, shows a test that leans on swap where it should not.
# Guests that outgrow the machine's memory slow down rather than fail at once. What slows them is
# pressure, the time every task waits on memory, and reads back from swap, not how little is
# available: the kernel keeps a reserve and cache it does not count as available. So run names
# pressure or swap reads past their lines beside the test's own failure, or as a warning when it
# passed, and prints a stretch under memory_floor only as a figure.
set -eu

here=$(dirname "$0")
proc=${KUBEHENGE_E2E_GUARD_PROC:-/proc}
interval=${KUBEHENGE_E2E_GUARD_INTERVAL:-5}
report_every=${KUBEHENGE_E2E_GUARD_REPORT:-60}
# Seconds the management node has to answer each read.
talos_timeout=4
ksm=${KUBEHENGE_E2E_GUARD_KSM:-/sys/kernel/mm/ksm}
management_record=''

# MiB of memory and swap together. Below it the kernel is about to choose a process to end, and
# collecting from the guests needs some hundreds of MiB of its own.
room_floor=1536
# MiB of memory available, swap not counted, and the seconds under it that run reports as a figure.
# With 10.2 to 11 GiB of guests the machine kept 1280 MiB available or more, with 12 GiB 476 to
# 520 MiB, and the tests passed without pressure.
memory_floor=1024
memory_floor_hold=60
# The lines that name a test whose guests strain the machine. Percent of 10 seconds in which every
# task that could run waited on memory: lanes that read nothing back from swap peaked at 9 %, and
# those that leaned on swap at 17 to 30 %. MiB read back from swap in a minute: the same lanes read
# 0, and those 570 to 1220.
pressure_line=10
swap_in_line=256
# Percent of the last minute in which every task that could run waited on memory: the machine
# thrashing, too slow to answer for itself.
stall_ceiling=50
# MiB free on each watched file system, which the guests' disks, the logs and the artifacts fill.
disk_floor=2048
# Memory kept from reclaim for the runner's agent and the steps it runs, which share its cgroup: a
# few hundred MiB for the agent, the rest for the test's own tools.
runner_memory=$((1024 * 1048576))

# counter <name>: the kernel's count of that event since boot, from vmstat.
counter() {
    awk -v name="$1" '$1 == name { n = $2 } END { print n + 0 }' "${proc}/vmstat" 2> /dev/null || echo 0
}

# sample <OOM kills before the watch> <pages swapped in before it> <path>...: one line of the record:
# the time, then each value as name=value, in MiB and in percent of the last minute. cache is the
# page cache but tmpfs, which swap backs. Each pressure comes twice: over the last minute, which the
# stall ceiling judges, and over the last 10 seconds as <kind>_<some|full>10, where a stall of a few
# seconds shows rather than averages away.
sample() {
    kills_before=$1 swapins_before=$2
    shift 2
    now=$(date -u +%T)
    line="${now} $(awk '/^MemAvailable:/ { a = $2 } /^SwapFree:/ { s = $2 } /^Cached:/ { c = $2 } /^Shmem:/ { m = $2 }
        /^Zswap:/ { p = $2 } /^Zswapped:/ { z = $2; zswap = 1 }
        END { printf "available=%d cache=%d swap_free=%d", a / 1024, (c - m) / 1024, s / 1024
            if (zswap) printf " zswapped=%d zswap_pool=%d", z / 1024, p / 1024 }' "${proc}/meminfo")"
    # Pages of 4 KiB that guests share through KSM, in MiB saved.
    [ ! -r "${ksm}/pages_sharing" ] || line="${line} ksm_saved=$(($(cat "${ksm}/pages_sharing") / 256))"
    for kind in memory io cpu; do
        [ -r "${proc}/pressure/${kind}" ] || continue
        line="${line} $(awk -v kind="${kind}" '{ for (i = 2; i <= NF; i++) {
                if ($i ~ /^avg60=/) { sub(/^avg60=/, "", $i); printf "%s%s_%s=%s", sep, kind, $1, $i; sep = " " }
                else if ($i ~ /^avg10=/) { sub(/^avg10=/, "", $i); printf "%s%s_%s10=%s", sep, kind, $1, $i; sep = " " } } }' \
            "${proc}/pressure/${kind}")"
    done
    kills=$(counter oom_kill)
    # Pages of 4 KiB, the size x86's kernel swaps.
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

# management <talosconfig> <file>: every interval until stopped, the management node's memory into
# the file, as name=value: mgmt_used (its memory less what it has available), mgmt_available and its
# memory pressure, named as the machine's are, with mgmt_ before them. The file goes while the
# talosconfig is missing or the node does not answer. A loop of its own, so that a node slow to
# answer never holds the guard's own samples back.
management() {
    config=$1 out=$2
    while :; do
        figures=''
        if [ -s "${config}" ]; then
            # The talosconfig lists every node: the first is asked, as talosctl reads one at a time.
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

# crossed <sample>: each floor the sample crosses, separated by "; ", or nothing.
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

# short <record>: the stretches the record's available memory stayed under memory_floor for
# memory_floor_hold seconds or more, in one line: their seconds together, the longest with its start
# and end, and the least memory available. Nothing when there is none.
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

# strained <record>: in one line, the record's most memory pressure over 10 seconds and its most MiB
# read back from swap in a minute, each with its time, if either passed its line. Nothing otherwise.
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

# report <why> <sample> <vmstat record>: what holds the memory when a floor is crossed: the guests by
# name, the largest other processes, the last minute of vmstat, the pressure, and what the kernel
# said of memory.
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

# stop <process group>: asks the test to end, so that its own traps run, then ends what is left of it.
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
        # Only while the test runs: before it there is nothing to end, and after it the floors are
        # Collect's to cross.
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
    # The test's processes are the OOM killer's to choose like any other's: the runner's protection,
    # which they would inherit from its agent, is not theirs.
    { echo 0 > "/proc/$$/oom_score_adj"; } 2> /dev/null || true
    # The sleep writes nowhere, so the log's pipe closes once this loop is ended.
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
    # Guests that strain the machine fail later as something else, such as a lost lease; the
    # pressure names the cause beside it.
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
            if (("ksm_saved" in v) && (ksmat == "" || v["ksm_saved"] + 0 > ksmsaved)) { ksmsaved = v["ksm_saved"] + 0; ksmat = $1 }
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
            if (ksmat != "") printf "most memory saved by KSM: %d MiB at %s\n", ksmsaved, ksmat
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

# ksmtuned (Proxmox VE's) merges only above 80 % memory use: with a threshold of all memory it merges
# from the start. Without it the kernel's own merging is started.
start_ksm() {
    if [ -f /etc/ksmtuned.conf ]; then
        sudo sed -i '/^KSM_THRES_COEF=/d' /etc/ksmtuned.conf
        echo 'KSM_THRES_COEF=100' | sudo tee -a /etc/ksmtuned.conf > /dev/null
        sudo systemctl restart ksmtuned 2> /dev/null || true
    fi
    echo 1 | sudo tee "${ksm}/run" > /dev/null 2>&1 || echo "page merging could not be started"
    grep -H . "${ksm}"/run "${ksm}"/pages_to_scan "${ksm}"/sleep_millisecs 2> /dev/null || true
}

protect() {
    # Whoever started this, up to init: the step's shell, the agent's worker and listener and what
    # started them; and the agent by name, with the services that keep it connected.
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
    # A cgroup's protection from reclaim holds only as far as each of its ancestors has as much.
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

usage="usage: $0 protect | ksm | watch <pid file> <record> [<vmstat record>] [<path>...] | run <pid file> <record> <command>... | peaks <record> | crossed <sample> | short <record> | strained <record>"
command=${1:-}
[ "$#" -eq 0 ] || shift
case ${command} in
    protect) protect ;;
    ksm) start_ksm ;;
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
    *)
        echo "${usage}" >&2
        exit 2
        ;;
esac

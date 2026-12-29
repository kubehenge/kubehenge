#!/bin/sh
# The logs and events of a lane's clusters, scanned for what a healthy run does not have. A lane
# sources this file after common.sh and calls scan_cluster for each cluster it reads logs of,
# scan_text for each log it holds as a file, and scan_report once.
#
#   scan_cluster <component prefix> <getter>   every pod's restarts, readiness, current and previous
#                                              logs, and the Warning events, read through the getter
#   scan_text <component> <file>               a log file, such as the interface's or a journal
#   scan_journal <container>                   the appliance's journal
#   scan_report <lane>                         the findings not in test/e2e/log-allow.txt
#
# Such a finding fails the lane when it is harm (scan_harms): an error of Kubehenge's own, a crash, a
# memory kill, a container restarted more than once, a pod not Ready at the end, or a CSI capacity
# request for a node without its zone. Any other line of a component Kubehenge only installs is
# reported, in <scan file without .txt>.reported, which test/e2e/ci/reported.sh gathers from every
# lane of a run.
#
# A getter prints what a GET of the Kubernetes API path it is given answers: kubectl get --raw on
# the runner, management_get in the appliance's lanes. KUBEHENGE_E2E_LOG_SCAN is fail or warn
# (default fail; warn shows the harm in the log and the job summary and the run goes on). The whole scan goes to
# KUBEHENGE_E2E_SCAN_FILE, which the workflow keeps with the lane's artefacts, and the grouped findings
# beside it (<scan file without .txt>.grouped) for test/e2e/ci/rescan.sh.
#
# Each finding is a line of component, kind, text, count and first occurrence. The allow-list
# (test/e2e/log-allow.txt) has one entry per line, "lane | component | pattern | reason", where lane
# and component are shell globs and the pattern an extended regular expression matched against
# "kind: text". Keep it short: what a lane causes on purpose is allowed in that lane only.

# shellcheck disable=SC2154 # the lane's work directory.
scan_dir() {
    scan_dir=${work}/scan
    mkdir -p "${scan_dir}"
}

# scan_add <component> <kind> <text file>: findings from lines of text, which start with a timestamp.
scan_lines() {
    scan_dir
    # A timestamp ends the first word of a line the API gave with timestamps=true.
    awk -v c="$1" -v k="$2" 'BEGIN { OFS = "\t" } {
        first = $1; text = $0; sub(/^[0-9T:.Z+-]+ /, "", text); gsub(/\t/, " ", text)
        # A journal names its host and process before the line, and a slog line of a file has its time alone.
        sub(/^[^ ]+ kubehenge\[[0-9]+\]: /, "", text)
        if (first ~ /^[{]/) first = match(text, /"time":"[^"]*"/) ? substr(text, RSTART + 8, RLENGTH - 9) : ""
        # A controller-runtime error line ends in "error" and a stack, after fields that differ on every
        # line, so drop those or the cut below leaves the error out and one finding looks like another.
        sub(/,"stacktrace":.*$/, "", text); gsub(/"(ts|time|reconcileID|requestId)":("[^"]*"|[0-9.]+),?/, "", text)
        print c, k, substr(text, 1, 1000), 1, first
    }' >> "${scan_dir}/findings"
}

scan_patterns='panic:|^panic|Traceback \(most recent|goroutine [0-9]+ \[|FATAL|level=(error|fatal)|"level":"(error|fatal|dpanic|panic|ERROR)"|"severity":"(ERROR|error)"|^(\S+ )?E[0-9]{4} [0-9:.]+|Reconciler error|reconcile error|out of memory|OOM|stack trace|(Liveness|Readiness|Startup) probe failed'

# scan_text <component> <file>
scan_text() {
    [ -s "$2" ] || return 0
    scan_dir
    scan_name=$(printf '%s' "$1" | tr '/ ' '__')
    cp "$2" "${scan_dir}/text-${scan_name}"
    grep -E "${scan_patterns}" "$2" | scan_lines "$1" log || true
}

# scan_journal <container>: the appliance's journal, which goes with its container.
scan_journal() {
    scan_dir
    pct exec "$1" -- journalctl --no-pager -o short-iso > "${scan_dir}/journal" || fail "reading the appliance's journal for the log scan failed"
    scan_text appliance "${scan_dir}/journal"
}

# scan_cluster <prefix> <getter>
scan_cluster() {
    scan_prefix=$1 scan_getter=$2
    scan_dir
    scan_one=${scan_dir}/${scan_prefix}
    mkdir -p "${scan_one}"
    "${scan_getter}" /api/v1/pods > "${scan_one}/pods.json" || fail "reading the pods of ${scan_prefix} for the log scan failed"
    "${scan_getter}" /api/v1/events > "${scan_one}/events.json" || fail "reading the events of ${scan_prefix} for the log scan failed"
    "${scan_getter}" /api/v1/nodes > "${scan_one}/nodes.json" || fail "reading the nodes of ${scan_prefix} for the log scan failed"
    # shellcheck disable=SC2016 # jq's variables.
    jq -r --arg p "${scan_prefix}" --slurpfile nodes "${scan_one}/nodes.json" '
        ($nodes[0].items | map(.metadata.name)) as $live
        | def comp: .metadata.namespace + "/" + (if .metadata.ownerReferences[0].kind == "ReplicaSet"
            then (.metadata.ownerReferences[0].name | sub("-[a-z0-9]+$"; ""))
            else (.metadata.ownerReferences[0].name // .metadata.name) end);
        .items[] | . as $pod | comp as $c
        | ((.status.containerStatuses // [])[] | select(.restartCount > 0)
            | [$p + ":" + $c + "/" + .name, (if .lastState.terminated.reason == "OOMKilled" then "oom" else "restart" end),
                "restarted, last exit \(.lastState.terminated.reason // "none") \(.lastState.terminated.exitCode // "") \(.lastState.terminated.message // "")",
                .restartCount, (.lastState.terminated.finishedAt // "")]),
          # A pod its controller deletes, as in a rollout, may end Failed or not Ready on its way out.
          # A pod on a node a rollout removed waits for the pod collector, as DaemonSet pods do.
          # A pod of a Job still starting, such as a token Job made a moment ago, is not a fault.
          # A pod the kubelet ended for a node shutdown stays Failed after its controller replaced it.
          (select(.metadata.deletionTimestamp == null or all(.metadata.ownerReferences[]?; .controller != true))
            | select(.spec.nodeName == null or (.spec.nodeName as $n | $live | index([$n]) != null))
            | select(.metadata.ownerReferences[0].kind != "Job" or now - ((.metadata.creationTimestamp // "1970-01-01T00:00:00Z") | fromdate) > 60)
            | select(.status.phase != "Failed" or (.status.message // "" | test("node shutdown") | not)
                  or all(.metadata.ownerReferences[]?; .controller != true))
            | select(.status.phase == "Pending" or .status.phase == "Failed"
                  or (.status.phase == "Running" and any(.status.conditions[]?; .type == "Ready" and .status != "True")))
            | [$p + ":" + $c, "notready", "pod \(.metadata.name) is \(.status.phase) and not Ready\(if .status.phase == "Failed" then ": \(.status.reason // "") \(.status.message // "")" else "" end)", 1, .metadata.creationTimestamp])
        | @tsv' "${scan_one}/pods.json" >> "${scan_dir}/findings" || fail "the pods of ${scan_prefix} are not what the log scan reads"
    # shellcheck disable=SC2016 # jq's variables.
    jq -r --arg p "${scan_prefix}" '.items[] | select(.type == "Warning")
        | [$p + ":" + (.involvedObject.namespace // "-") + "/" + (.involvedObject.kind // "-" | ascii_downcase) + "/" + (.involvedObject.name // "-" | sub("-[a-z0-9]{5,10}(-[a-z0-9]{5})?$"; "")),
            "event", "\(.reason): \(.message)", (.count // 1), (.firstTimestamp // .eventTime // "")] | @tsv' \
        "${scan_one}/events.json" >> "${scan_dir}/findings" || fail "the events of ${scan_prefix} are not what the log scan reads"
    # The Add-on Provider for Helm's memory as the kubelet reports it, which no limit holds: a run that
    # restarts it shows in the findings, and this shows how near it came.
    for scan_node in $("${scan_getter}" /api/v1/nodes 2> /dev/null | jq -r '.items[].metadata.name' | tr -d '\r' || true); do
        "${scan_getter}" "/api/v1/nodes/${scan_node}/proxy/stats/summary" 2> /dev/null | jq -r --arg p "${scan_prefix}" '
            .pods[]? | select(.podRef.namespace == "helm-addon-system") | .containers[]?
            | "\($p) \(.name): working set \((.memory.workingSetBytes // 0) / 1048576 | floor) MiB, rss \((.memory.rssBytes // 0) / 1048576 | floor) MiB"' || true
    done
    # Every container's log, and the previous one's where it restarted.
    jq -r '.items[] | . as $pod | (.status.containerStatuses // [])[]
        | [$pod.metadata.namespace, $pod.metadata.name, .name, (.restartCount > 0 | tostring), (.state.running != null | tostring)] | @tsv' "${scan_one}/pods.json" | tr -d '\r' > "${scan_one}/containers"
    while IFS="$(printf '\t')" read -r scan_ns scan_pod scan_container scan_restarted scan_running; do
        scan_comp=${scan_prefix}:${scan_ns}/${scan_pod}/${scan_container}
        scan_comp=$(printf '%s' "${scan_comp}" | sed -E 's|/([a-z0-9-]+)-[a-z0-9]{5,10}-[a-z0-9]{5}/|/\1/|; s|/([a-z0-9-]+)-[a-z0-9]{5}/|/\1/|')
        scan_path="/api/v1/namespaces/${scan_ns}/pods/${scan_pod}/log?container=${scan_container}&timestamps=true&tailLines=5000"
        "${scan_getter}" "${scan_path}" > "${scan_one}/log" 2> /dev/null || : > "${scan_one}/log"
        cat "${scan_one}/log" >> "${scan_one}/all.log"
        grep -E "${scan_patterns}" "${scan_one}/log" | scan_lines "${scan_comp}" log || true
        # The controller always logs as it starts, so an empty log means its lines are lost.
        if [ "${scan_running}" = true ] && [ "${scan_comp}" = management:kubehenge-system/kubehenge-controller/controller ] && [ ! -s "${scan_one}/log" ]; then
            printf '%s\tempty\tthe log is empty\t1\t\n' "${scan_comp}" >> "${scan_dir}/findings"
        fi
        if [ "${scan_restarted}" = true ]; then
            "${scan_getter}" "${scan_path}&previous=true" > "${scan_one}/log" 2> /dev/null || : > "${scan_one}/log"
            cat "${scan_one}/log" >> "${scan_one}/all.log"
            grep -E "${scan_patterns}" "${scan_one}/log" | scan_lines "${scan_comp}" log || true
        fi
    done < "${scan_one}/containers"
}

# scan_get_admin <path>: a GET of the management cluster's API with the admin kubeconfig an appliance lane
# holds after management_credentials.
# shellcheck disable=SC2154 # the lane's management_api.
scan_get_admin() {
    curl -sS --fail --cacert "${work}/management-ca.crt" --cert "${work}/management.crt" --key "${work}/management.key" "${management_api}$1"
}

scan_crash='panic:|^panic|"level":"d?panic"|goroutine [0-9]+ \[|Traceback \(most recent|stack trace|out of memory|OOM'

# scan_harms <component> <kind> <text> <count>: whether a finding the allow-list does not name fails the
# lane. A restart's count is that of the container restarted most often.
scan_harms() {
    # The CSI plugin asked for the capacity of a node without its zone label, which fails without end.
    case $3 in *'zone must be provided'*) return 0 ;; *) ;; esac
    case $2 in
        oom | notready | empty) return 0 ;;
        restart)
            [ "${KUBEHENGE_E2E_RESTARTS:-fail}" != report ] || return 1
            [ "$4" -le 1 ] || return 0
            ;;
        event)
            case "$1 $3" in
                management:*/cluster/* | *:kubehenge-system/configmap/* | *' VolumeCopyFailed: '*) return 0 ;;
                *) return 1 ;;
            esac
            ;;
        *) ! printf '%s\n' "$3" | grep -Eq -- "${scan_crash}" || return 0 ;;
    esac
    case $1 in appliance | interface | *:kubehenge-system/*) return 0 ;; *) ;; esac
    case ${1##*/} in kubehenge-*) return 0 ;; *) return 1 ;; esac
}

# scan_judge <lane> <grouped> <allow-list> <failing out> <reported out>: prints each grouped finding,
# marked allowed, FINDING or REPORTED, and writes those the allow-list does not name to the two files.
scan_judge() {
    scan_dir
    # The allow-list as lane, component, pattern and reason with tabs between. The pattern may hold a | of
    # its own, so the reason is what follows the last |.
    awk -F '|' 'BEGIN { OFS = "\t" } function trim(s) { gsub(/^ +| +$/, "", s); return s }
        /^ *(#|$)/ { next }
        { p = $3; for (i = 4; i < NF; i++) p = p "|" $i; print trim($1), trim($2), trim(p), trim($NF) }' "$3" > "${scan_dir}/allow"
    : > "$4"
    : > "$5"
    while IFS="$(printf '\t')" read -r scan_c scan_k scan_t scan_n scan_f; do
        scan_hit=
        while IFS="$(printf '\t')" read -r scan_al scan_ac scan_ap scan_ar; do
            # shellcheck disable=SC2254 # the lane and component are globs.
            case "$1" in ${scan_al}) ;; *) continue ;; esac
            # shellcheck disable=SC2254
            case "${scan_c}" in ${scan_ac}) ;; *) continue ;; esac
            if printf '%s: %s\n' "${scan_k}" "${scan_t}" | grep -Eq -- "${scan_ap}"; then
                scan_hit=${scan_ar}
                break
            fi
        done < "${scan_dir}/allow"
        if [ -n "${scan_hit}" ]; then
            printf 'allowed (%s): ' "${scan_hit}"
        else
            # shellcheck disable=SC2310 # the answer is the condition.
            if scan_harms "${scan_c}" "${scan_k}" "${scan_t}" "${scan_n}"; then
                printf 'FINDING: '
                scan_to=$4
            else
                printf 'REPORTED: '
                scan_to=$5
            fi
            printf '%s\t%s\t%s\t%s\t%s\n' "${scan_c}" "${scan_k}" "${scan_t}" "${scan_n}" "${scan_f}" >> "${scan_to}"
        fi
        printf '%s | %s | %s | x%s | first %s\n' "${scan_c}" "${scan_k}" "${scan_t}" "${scan_n}" "${scan_f}"
    done < "$2"
}

# scan_summary <lane> <failing>: the findings in the job summary, where GitHub gives one.
scan_summary() {
    [ -n "${GITHUB_STEP_SUMMARY:-}" ] || return 0
    {
        printf '### Log scan findings in %s (advisory, not failing this run)\n\n' "$1"
        awk -F '\t' -v q='`' '{ printf "- %s%s: %s: %s%s (x%s, first %s)\n", q, $1, $2, $3, q, $4, $5 }' "$2"
    } >> "${GITHUB_STEP_SUMMARY}"
}

# scan_report <lane>: groups the findings, marks those the allow-list names, writes the whole scan
# to KUBEHENGE_E2E_SCAN_FILE and fails (or warns) on the harm among the rest.
scan_report() {
    scan_lane=$1
    scan_dir
    scan_out=${KUBEHENGE_E2E_SCAN_FILE:-${KUBEHENGE_E2E_SCAN_DIR:-${scan_dir}}/log-scan-${scan_lane}.txt}
    mkdir -p "$(dirname "${scan_out}")"
    scan_allow=${KUBEHENGE_E2E_LOG_ALLOW:-$(dirname "$0")/log-allow.txt}
    touch "${scan_dir}/findings"
    # One line per component, kind and text, with the first occurrence kept and the count summed, or for
    # restarts the highest of one container.
    awk -F '\t' 'BEGIN { OFS = "\t" } {
        key = $1 "\t" $2 "\t" $3
        if (!(key in n)) { order[++m] = key; first[key] = $5 }
        if ($2 != "restart") n[key] += $4
        else if ($4 + 0 > n[key]) n[key] = $4 + 0
        if ($5 != "" && (first[key] == "" || $5 < first[key])) first[key] = $5
    } END { for (i = 1; i <= m; i++) print order[i], n[order[i]], first[order[i]] }' "${scan_dir}/findings" > "${scan_dir}/grouped"
    cp "${scan_dir}/grouped" "${scan_out%.txt}.grouped"
    {
        printf 'log scan of %s: component, kind, text, count, first occurrence\n' "${scan_lane}"
        scan_judge "${scan_lane}" "${scan_dir}/grouped" "${scan_allow}" "${scan_dir}/failing" "${scan_out%.txt}.reported"
    } > "${scan_out}"
    # The whole scan, the logs too, for the lane's artefacts.
    for scan_all in "${scan_dir}"/*/all.log; do
        [ ! -f "${scan_all}" ] || cp "${scan_all}" "${scan_out%.txt}-$(basename "$(dirname "${scan_all}")").log"
    done
    # The lanes inside the Proxmox VE container keep no files, so the log has the scan too.
    cat "${scan_out}"
    if [ -s "${scan_dir}/failing" ]; then
        scan_count=$(wc -l < "${scan_dir}/failing")
        printf '%s findings in the logs of %s that the allow-list does not name:\n' "${scan_count}" "${scan_lane}" >&2
        awk -F '\t' '{ printf "  %s: %s: %s (x%s, first %s)\n", $1, $2, $3, $4, $5 }' "${scan_dir}/failing" >&2
        if [ "${KUBEHENGE_E2E_LOG_SCAN:-fail}" = fail ]; then
            fail "the logs of ${scan_lane} hold ${scan_count} findings not in test/e2e/log-allow.txt, listed above (the whole scan: ${scan_out})"
        fi
        printf 'WARNING: the log scan only warns (KUBEHENGE_E2E_LOG_SCAN=warn), so the lane goes on\n' >&2
        scan_summary "${scan_lane}" "${scan_dir}/failing"
    fi
}

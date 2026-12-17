#!/bin/sh
set -eu

name=$1
guard=$2
guests=$3
dir=$(dirname "$0")
api="repos/${GITHUB_REPOSITORY:?}/check-runs"

id=$(gh api "${api}" -f name="${name}" -f head_sha="${GITHUB_SHA:?}" -f status=in_progress \
    --jq .id) || exit 0

report() {
    date -u +%T
    uptime
    echo
    free -m
    echo
    tail -n 3 "${guard}" || true
    "${dir}/guard.sh" peaks "${guard}" || true
    echo
    "${dir}/guests.sh" summary "${guests}" || true
}

# A check run's text holds at most 65535 characters.
send() {
    # shellcheck disable=SC2310 # a report that fails to go out is tried again the next minute.
    report 2>&1 | tail -c 60000 | jq -Rs "$1" | gh api -X PATCH "${api}/${id}" --input - > /dev/null ||
        true
}

# shellcheck disable=SC2016 # jq's filter, whose backticks fence the text as code.
update='{output: {title: "The runner, each minute", summary: "Load, memory and each VM by minute.", text: ("```\n" + . + "```")}}'
stop() {
    send "${update} + {status: \"completed\", conclusion: \"neutral\"}"
    exit 0
}
trap stop TERM

while :; do
    send "${update}"
    sleep 60 &
    wait $! || true
done

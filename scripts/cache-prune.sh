#!/bin/sh
set -eu

usage="usage: $0 newest|all <ref> | templates <ref> <file>"
mode=${1:?${usage}}
ref=${2:?${usage}}
repo=${GITHUB_REPOSITORY:?}

entries=$(gh api --paginate -X GET "repos/${repo}/actions/caches" -f ref="${ref}" -f per_page=100 \
    --jq '.actions_caches[] | "\(.id) \(.created_at) \(.size_in_bytes) \(.key)"')
case "${mode}" in
    all) doomed=$(printf '%s\n' "${entries}" | grep . || true) ;;
    templates)
        current=${3:?${usage}}
        doomed=$(printf '%s\n' "${entries}" | grep . | awk 'NR == FNR { keep[$1] = 1; next }
            $4 ~ /^e2e-template-/ && !($4 in keep)' "${current}" - || true)
        ;;
    newest)
        doomed=$(printf '%s\n' "${entries}" | grep . | sort -k2,2r | awk '{
            key = $4; family = ""
            if (match(key, /^(ci|website|e2e-go|e2e-pve)-/)) family = substr(key, 1, RLENGTH)
            else if (key ~ /^e2e-(template|releases)-.*-[0-9a-f]+$/) { family = key; sub(/[0-9a-f]+$/, "", family) }
            else if (key ~ /^fuzz-.*-[0-9]+$/) { family = key; sub(/[0-9]+$/, "", family) }
            else if (key ~ /^tools-.*-[0-9a-f]+$/) { family = key; sub(/[0-9a-f]+$/, "", family) }
            if (family == "") next
            if (family in kept) print; else kept[family] = 1
        }' || true)
        ;;
    *)
        echo "${usage}" >&2
        exit 2
        ;;
esac
[ -n "${doomed}" ] || {
    echo "nothing to delete on ${ref}"
    exit 0
}
printf '%s\n' "${doomed}" | while read -r id created size key; do
    gh api -X DELETE "repos/${repo}/actions/caches/${id}" > /dev/null
    echo "deleted ${key} ($((size / 1048576)) MiB, saved ${created}) on ${ref}"
done

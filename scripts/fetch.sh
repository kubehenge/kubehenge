#!/bin/sh
# GitHub's release download address can answer 504 for hours while its API serves the
# same file, so once it fails, later release assets of the run come through the API.
set -eu

url=${1:?usage: $0 <url> <output file>}
output=${2:?usage: $0 <url> <output file>}
marker=${KUBEHENGE_FETCH_STATE:-${TMPDIR:-/tmp}/kubehenge-fetch-releases-down}

api() {
    api_path=$1
    shift
    if [ -n "${GITHUB_TOKEN:-}" ]; then
        set -- -H "Authorization: Bearer ${GITHUB_TOKEN}" "$@"
    fi
    curl -fsSL --proto '=https' --retry 8 --retry-all-errors --tlsv1.2 "$@" "https://api.github.com/${api_path}"
}

release_asset() {
    path=${url#https://github.com/}
    repository=${path%%/releases/download/*}
    tag_asset=${path#*/releases/download/}
    asset_id=$(api "repos/${repository}/releases/tags/${tag_asset%%/*}" |
        jq -r --arg name "${tag_asset#*/}" '.assets[] | select(.name == $name) | .id')
    if [ -z "${asset_id}" ]; then
        echo "fetch: ${tag_asset#*/} is not an asset of ${repository} ${tag_asset%%/*}" >&2
        return 1
    fi
    api "repos/${repository}/releases/assets/${asset_id}" -H 'Accept: application/octet-stream' -o "${output}"
}

raw_file() {
    path=${url#https://raw.githubusercontent.com/}
    repository=${path%"/${path#*/*/}"}
    ref_file=${path#*/*/}
    ref=$(printf '%s' "${ref_file%%/*}" | sed 's/+/%2B/g')
    api "repos/${repository}/contents/${ref_file#*/}?ref=${ref}" -H 'Accept: application/vnd.github.raw' -o "${output}"
}

marked() {
    if [ -n "${KUBEHENGE_FETCH_STATE:-}" ]; then
        [ -e "${marker}" ]
    else
        recent=$(find "${marker}" -mmin -10 2> /dev/null || true)
        [ -n "${recent}" ]
    fi
}

ok=0
case "${url}" in
    https://github.com/*/*/releases/download/*/*)
        # shellcheck disable=SC2310 # a failure of marked or curl is the branch taken.
        if ! marked; then
            if curl -fsSL --proto '=https' --retry 2 --retry-all-errors --tlsv1.2 -o "${output}" "${url}"; then
                ok=1
            else
                : > "${marker}"
            fi
        fi
        # shellcheck disable=SC2310 # its failure is the message below.
        if [ "${ok}" -eq 0 ] && release_asset; then ok=1; fi
        ;;
    https://raw.githubusercontent.com/*/*/*/*)
        # shellcheck disable=SC2310 # a failure of curl or raw_file is the branch taken.
        if curl -fsSL --proto '=https' --retry 2 --retry-all-errors --tlsv1.2 -o "${output}" "${url}" || raw_file; then ok=1; fi
        ;;
    *)
        if curl -fsSL --proto '=https' --retry 8 --retry-all-errors --tlsv1.2 -o "${output}" "${url}"; then ok=1; fi
        ;;
esac
if [ "${ok}" -eq 0 ]; then
    rm -f "${output}"
    echo "fetch: could not download ${url}" >&2
    exit 1
fi

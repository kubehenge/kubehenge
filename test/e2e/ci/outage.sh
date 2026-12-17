#!/bin/sh
set -eu

log=${1:?usage: $0 <test log>}
[ -f "${log}" ] || exit 1

hosts='ghcr\.io|registry\.k8s\.io|docker\.io|quay\.io|github\.com|githubusercontent\.com'
status='status( code)?:? 5[0-9]{2}|HTTP/[0-9.]+ 5[0-9]{2}|service unavailable|bad gateway'

pull=$(grep -Ei -m 1 -- "Failed to pull image.*(docker\.io|quay\.io|ghcr\.io).*(dial tcp [^ ]*:443: i/o timeout|TLS handshake timeout)" "${log}") || pull=
if [ -n "${pull}" ]; then
    printf '%s\n' "${pull}" | sed 's/^ *//'
    exit 0
fi

block=$(awk '/^Error: / { text = ""; left = 20 } left > 0 { text = text $0 "\n"; left-- } END { printf "%s", text }' "${log}")
printf '%s' "${block}" | grep -Eiq -- "${hosts}" || exit 1
line=$(printf '%s' "${block}" | grep -Ei -m 1 -- "${status}") || exit 1
printf '%s\n' "${line}" | sed 's/^ *//'

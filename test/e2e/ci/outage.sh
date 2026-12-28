#!/bin/sh
# Whether an outside outage ended an end-to-end test (e2e-try.yml): the last "Error:" block of its
# log, which is where OpenTofu and Helm end, shows a 5xx, "service unavailable" or a TLS internal
# error from a registry or a download host. So does an image pull that timed out reaching one of
# the big registries, as the cluster events in the log show it. So does Talos's etcd left Failed on
# an image pull that a registry answered with 429 or 5xx, or that timed out, unless the apply
# completed or a test failed after it. Nothing else counts, whatever the rest of the log holds.
#
#   test/e2e/ci/outage.sh <test log>
#
# Prints the status line and succeeds when it was an outage.
set -eu

log=${1:?usage: $0 <test log>}
[ -f "${log}" ] || exit 1

hosts='ghcr\.io|registry\.k8s\.io|docker\.io|quay\.io|github\.com|githubusercontent\.com'
status='status( code)?:? 5[0-9]{2}|HTTP/[0-9.]+ 5[0-9]{2}|service unavailable|bad gateway'
status="${status}|remote error: tls: internal error"

pull=$(grep -Ei -m 1 -- "Failed to pull image.*(docker\.io|quay\.io|ghcr\.io).*(dial tcp [^ ]*:443: i/o timeout|TLS handshake timeout)" "${log}") || pull=
if [ -n "${pull}" ]; then
    printf '%s\n' "${pull}" | sed 's/^ *//'
    exit 0
fi

# Talos never tries that pull again, and OpenTofu reports it in a warning, wrapped over lines up to
# the first blank one.
refused='(429|5[0-9]{2}) (too many requests|internal server error|bad gateway|service unavailable|gateway time-?out)'
refused="${refused}|status( code)?:? (429|5[0-9]{2})|i/o timeout|TLS handshake timeout"
etcd=$(awk '/Apply complete!|^FAIL/ { text = ""; on = 0 } /service "etcd" not in/ { on = 1 }
    /^[[:space:]]*$/ { on = 0 } on { sub(/^[[:space:]]+/, ""); text = text $0 " " }
    END { printf "%s", text }' "${log}")
line=$(printf '%s' "${etcd}" | grep -Eio -- "current state \[Failed\][^*]*failed to pull image \"(${hosts})/[^*]*") || line=
line=$(printf '%s' "${line}" | grep -Eio -m 1 -- "${refused}") || line=
if [ -n "${line}" ]; then
    printf 'etcd image pull: %s\n' "${line}" | head -n 1
    exit 0
fi

# A block runs on for a screenful at most: OpenTofu wraps a chart's error over a dozen lines.
block=$(awk '/^Error: / { text = ""; left = 20 } left > 0 { text = text $0 "\n"; left-- } END { printf "%s", text }' "${log}")
printf '%s' "${block}" | grep -Eiq -- "${hosts}" || exit 1
line=$(printf '%s' "${block}" | grep -Ei -m 1 -- "${status}") || exit 1
printf '%s\n' "${line}" | sed 's/^ *//'

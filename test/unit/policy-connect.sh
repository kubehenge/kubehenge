#!/bin/sh
set -eu

lane=$(dirname "$0")/../e2e/workload-cluster.sh
connects=$(sed -n '/^server_ip=/,/^connect() /p' "${lane}" | sed 1d)
failures=0
for pair in '10.244.1.5 10.244.1.5:8080' 'fd5e::5 [fd5e::5]:8080'; do
    # shellcheck disable=SC2034,SC2329 # the eval'd lines of the lane use them.
    got=$(
        kubectl() { for arg in "$@"; do case ${arg} in *:8080) printf '%s' "${arg}" ;; *) ;; esac; done; }
        work=/nowhere server_ip=${pair%% *}
        eval "${connects}"
        connect
    )
    if [ "${got}" != "${pair#* }" ]; then
        printf 'FAIL: the network policy check connects to %s, wanted %s\n' "${got}" "${pair#* }"
        failures=$((failures + 1))
    fi
done
[ "${failures}" -eq 0 ]

#!/bin/sh
set -eu

in=${1:?usage: $0 <directory of the e2e-log-scan-* artefacts>}
for list in "${in}"/e2e-log-scan-*/*.reported; do
    [ -f "${list}" ] || continue
    lane=$(basename "$(dirname "${list}")")
    awk -v lane="${lane#e2e-log-scan-}" '{ print lane "\t" $0 }' "${list}"
done | awk -F '\t' '!seen[$1 FS $2 FS $3 FS $4]++'

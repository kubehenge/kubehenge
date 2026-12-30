#!/bin/sh
set -eu

distribution=$1
kubernetes=${2:-}
cd "$(dirname "$0")/.."

staged=/etc/kubehenge-build
rm -rf "${staged}"
cp -a . "${staged}"
transactional-update --non-interactive run sh "${staged}/leap/node.sh" "${distribution}" "${kubernetes}"
rm -rf "${staged}"
touch built

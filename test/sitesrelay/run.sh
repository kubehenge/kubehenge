#!/bin/sh
set -eu

usage="usage: $0 <kubehenge binary> <empty directory>"
binary=${1:?${usage}}
into=${2:?${usage}}
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "${here}/../.." && pwd)
commit=$(sed -n '/capmox_build = {/,/^  }/s/^ *commit *= *"\(.*\)"/\1/p' "${repo}/management-cluster/versions.tf")
module=github.com/ionos-cloud/cluster-api-provider-proxmox
cp "${here}/go.mod" "${here}/relay_test.go" "${into}/"
mkdir "${into}/capmox"
cd "${into}"
source=$(go mod download -json "${module}@${commit}" | jq -r .Dir)
cp -R "${source}/." capmox/
chmod -R u+w capmox
for fix in "${repo}/scripts/capmox-patches"/*.patch; do
    patch -d capmox -p1 --batch --forward --quiet < "${fix}"
done
go mod edit "-require=${module}@v0.9.2" "-replace=${module}=./capmox"
go mod tidy
SITES_BINARY=${binary} go test -count=1 -v ./...

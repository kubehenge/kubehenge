#!/bin/sh
set -eu

usage="usage: $0 <ko directory> <provider> <repository> [ko flags]"
kodir=${1:?${usage}}
provider=${2:?${usage}}
repository=${3:?${usage}}
shift 3
scripts=$(cd "$(dirname "$0")" && pwd)
sh "${scripts}/ko.sh" "${kodir}"
versions=${scripts}/../management-cluster/versions.tf
block=$(echo "${provider}" | tr - _)_build
field() {
    sed -n "/${block} = {/,/^  }/s/^ *$1 *= *\"\(.*\)\"/\1/p" "${versions}"
}
upstream=$(field upstream)
package=$(field package)
release=$(field release)
commit=$(field commit)
go=$(field go)
base=$(field base_image)
image=$(field image)
if [ -z "${upstream}" ] || [ -z "${package}" ] || [ -z "${release}" ] || [ -z "${commit}" ] || [ -z "${go}" ] ||
    [ -z "${base}" ] || [ -z "${image}" ]; then
    echo "provider-image: ${block} in ${versions} is missing or incomplete" >&2
    exit 1
fi

src=$(mktemp -d)
archive=$(mktemp)
trap 'rm -rf "$src" "$archive"' EXIT
# To a file, which curl can start again on a retry, where a pipe could not.
curl -fsSL --proto '=https' --retry 8 --retry-all-errors -o "${archive}" "https://github.com/${upstream}/archive/${commit}.tar.gz" || {
    echo "provider-image: could not download ${upstream} at ${commit}" >&2
    exit 1
}
tar -xzf "${archive}" -C "${src}" --strip-components=1
for fix in "${scripts}/${provider}-patches"/*.patch; do
    [ -e "${fix}" ] || continue
    patch -d "${src}" -p1 --batch --forward --quiet < "${fix}"
done
tests=$(field tests)
if [ -n "${tests}" ]; then
    # shellcheck disable=SC2086 # tests is a list of packages.
    (cd "${src}" && GOTOOLCHAIN=${go} CGO_ENABLED=0 go test -count=1 ${tests}) >&2 || {
        echo "provider-image: the tests of ${block}'s patched source failed" >&2
        exit 1
    }
fi

build() {
    (cd "${src}" && GOTOOLCHAIN=${go} GOFLAGS='-trimpath -buildvcs=false' CGO_ENABLED=0 KO_DEFAULTBASEIMAGE=${base} \
        KO_DOCKER_REPO=${repository} "${kodir}/ko" build --bare --platform=linux/amd64 --sbom=none \
        --tags "${release}-$(printf %.12s "${commit}")" "$@" "${package}")
}
digest=$(build --push=false "$@")
digest=${digest##*@}
if [ "${digest}" != "${image##*@}" ]; then
    echo "provider-image: built ${digest} from ${commit}, but ${block} names ${image##*@}" >&2
    exit 1
fi
ref=$(build "$@")
if [ "${ref##*@}" != "${digest}" ]; then
    echo "provider-image: pushed ${ref##*@}, not ${digest}" >&2
    exit 1
fi
echo "${repository}@${digest}"

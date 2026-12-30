#!/bin/sh
# Unit test of appliance/mcpb/launch.sh, which starts the bundle's command line for the system it
# runs on, and of the names `make client` gives the binaries in the bundle.
#
#   test/unit/mcpb.sh
set -eu

here=$(dirname "$0")
work=$(mktemp -d)
trap 'rm -rf "${work}"' EXIT
mkdir "${work}/bin" "${work}/server"
cp "${here}/../../appliance/mcpb/launch.sh" "${work}/server/"
# shellcheck disable=SC2016 # the fake uname expands these itself
printf '#!/bin/sh\ncase $1 in -s) echo "${SYSTEM}" ;; *) echo "${PROCESSOR}" ;; esac\n' > "${work}/bin/uname"
chmod 755 "${work}/bin/uname"

fail() {
    echo "mcpb: $*" >&2
    exit 1
}

names=$(sed -n '/^MCPB_BINARIES :=/,/[^\\]$/p' "${here}/../../Makefile" | grep -o ':kubehenge-[A-Za-z0-9_-]*' | tr -d ':')
for system in Darwin-arm64 Darwin-x86_64 Linux-aarch64 Linux-x86_64; do
    echo "${names}" | grep -qx "kubehenge-${system}" || fail "the Makefile puts no kubehenge-${system} in the bundle"
    # shellcheck disable=SC2016 # the fake binary expands these itself
    printf '#!/bin/sh\necho "${0##*/}" "$@"\n' > "${work}/server/kubehenge-${system}"
    chmod 644 "${work}/server/kubehenge-${system}"
    got=$(SYSTEM=${system%-*} PROCESSOR=${system#*-} PATH="${work}/bin:${PATH}" \
        sh "${work}/server/launch.sh" mcp "https://an address" --client "Claude Desktop")
    want="kubehenge-${system} mcp https://an address --client Claude Desktop"
    [ "${got}" = "${want}" ] || fail "on ${system}: expected '${want}', saw '${got}'"
done
echo "mcpb: passed"

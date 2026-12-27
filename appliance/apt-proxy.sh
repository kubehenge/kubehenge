#!/bin/sh
# Gives the appliance's apt the proxy saved in Setup, over the installer's in 80kubehenge-proxy, and
# installs unattended-upgrades once such a proxy is there.
#
#   apt-proxy.sh [install]
set -eu

R=${KUBEHENGE_ROOT:-}
conf=${R}/etc/apt/apt.conf.d/81kubehenge-proxy

installed() {
    dpkg-query -W -f '${Status}' unattended-upgrades 2> /dev/null | grep -q 'ok installed'
}

apt() {
    DEBIAN_FRONTEND=noninteractive apt-get -q -o Acquire::http::Timeout=20 -o Acquire::https::Timeout=20 -o DPkg::Lock::Timeout=600 "$@"
}

if [ "${1:-}" != install ]; then
    # The interface's user writes this file and root's apt reads the result: nothing that could end
    # the quoted value gets through.
    url=$(sed -n 's/^HTTPS_PROXY=//p' "${R}/var/lib/kubehenge/headlamp-proxy.env" 2> /dev/null | head -n 1)
    if ! printf '%s\n' "${url}" | LC_ALL=C grep -qE '^https?://[^"[:space:][:cntrl:]]+$'; then
        rm -f "${conf}"
        exit 0
    fi
    umask 077
    printf 'Acquire::http::Proxy "%s";\nAcquire::https::Proxy "%s";\n' "${url}" "${url}" > "${conf}.new"
    mv "${conf}.new" "${conf}"
    # A unit of its own, so that a proxy saved while it runs is still picked up. It fails while one
    # already runs.
    # shellcheck disable=SC2310 # a failed query counts as not installed
    installed || systemd-run --quiet --no-block --collect --unit=kubehenge-unattended-upgrades sh "$0" install || true
    exit 0
fi

exec 9> "${R}/run/kubehenge-apt.lock"
flock 9
# shellcheck disable=SC2310 # as above
while ! installed; do
    seen=$(cat "${conf}" 2> /dev/null || true)
    if apt update && apt -y install unattended-upgrades; then
        printf 'APT::Periodic::Update-Package-Lists "1";\nAPT::Periodic::Unattended-Upgrade "1";\n' > "${R}/etc/apt/apt.conf.d/20auto-upgrades"
        break
    fi
    # Tried again only where the proxy changed meanwhile.
    now=$(cat "${conf}" 2> /dev/null || true)
    [ "${now}" != "${seen}" ] || exit 1
done

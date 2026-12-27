#!/bin/sh
# Gives the appliance's apt the proxy saved in Setup, over the installer's in 80kubehenge-proxy, and
# installs unattended-upgrades once such a proxy is there.
#
#   apt-proxy.sh [start|install]
set -eu

R=${KUBEHENGE_ROOT:-}
conf=${R}/etc/apt/apt.conf.d/81kubehenge-proxy
# What it writes lies in the release's directory, so a rollback takes it away.
share=${R}/usr/local/share/kubehenge/appliance
out=${share}/apt-proxy.conf
bundle=${share}/apt-proxy-ca.pem
envfile=${R}/var/lib/kubehenge/headlamp-proxy.env
name='[A-Za-z0-9]([-A-Za-z0-9.]*[A-Za-z0-9])?'

installed() {
    dpkg-query -W -f '${Status}' unattended-upgrades 2> /dev/null | grep -q 'ok installed'
}

apt() {
    DEBIAN_FRONTEND=noninteractive apt-get -q -o Acquire::http::Timeout=20 -o Acquire::https::Timeout=20 -o DPkg::Lock::Timeout=600 "$@"
}

value() {
    if [ -f "${envfile}" ] && [ ! -L "${envfile}" ]; then
        sed -n "s/^$1=//p" "${envfile}" | head -n 1
    fi
}

# The exceptions that are host names, and the hosts apt has sources on that one of them covers.
direct() {
    hosts=$(cat "${R}/etc/apt/sources.list" "${R}"/etc/apt/sources.list.d/* 2> /dev/null |
        grep -v '^[[:space:]]*#' | grep -oE '://[^/[:space:]]+' |
        sed -e 's|^://||' -e 's|.*@||' -e 's|:[0-9]*$||' | grep -E "^${name}\$" || true)
    exceptions=$(value NO_PROXY)
    exceptions=$(printf '%s\n' "${exceptions}" | tr ',' '\n' | grep -E "^(\*?\.)?${name}\$" || true)
    set -f
    {
        printf '%s\n' "${exceptions}" | grep -E "^${name}\$" || true
        for e in ${exceptions}; do
            e=${e#\*}
            for h in ${hosts}; do
                case .${h} in *".${e#.}") echo "${h}" ;; *) ;; esac
            done
        done
    } | sort -u | sed 's|.*|Acquire::http::Proxy::& "DIRECT";\nAcquire::https::Proxy::& "DIRECT";|'
    set +f
}

if [ "${1:-}" = install ]; then
    exec 9> "${R}/run/kubehenge-apt.lock"
    for _ in 1 2 3 4 5 6 7 8 9 10; do
        flock 9
        # shellcheck disable=SC2310 # a failed query counts as not installed
        ! installed || exit 0
        # shellcheck disable=SC2310 # the status is what decides here
        if apt update && apt -y install unattended-upgrades; then
            printf 'APT::Periodic::Update-Package-Lists "1";\nAPT::Periodic::Unattended-Upgrade "1";\n' > "${R}/etc/apt/apt.conf.d/20auto-upgrades"
            exit 0
        fi
        # Free between the tries, for the installer's own run.
        flock -u 9
        sleep 60
    done
    exit 1
fi

if [ "${1:-}" = start ]; then
    # The 0.6.x updater puts only the units it knows in place, and none enables the watch.
    for unit in kubehenge-headlamp-env.path kubehenge-headlamp-env.service; do
        [ -e "${R}/etc/systemd/system/${unit}" ] || install -m 0644 "${share}/${unit}" "${R}/etc/systemd/system/${unit}"
    done
    systemctl daemon-reload
    systemctl enable --quiet --now --no-block kubehenge-headlamp-env.path
fi

# The interface's user writes this file and root's apt reads the result: nothing that could end
# the quoted value gets through.
url=$(value HTTPS_PROXY | sed -e 's|^[Hh][Tt][Tt][Pp]://|http://|' -e 's|^[Hh][Tt][Tt][Pp][Ss]://|https://|')
usable=
if printf '%s\n' "${url}" | LC_ALL=C grep -qE '^https?://[^"[:space:][:cntrl:]]+$'; then
    usable=1
fi

# An https proxy with a certificate of the site's own: apt trusts it for the proxy alone. Where apt
# cannot be told so, as for an IPv6 address, the installer's proxy stays.
cainfo=
authorities=$(value SSL_CERT_FILE)
if [ -n "${usable}" ] && [ -n "${authorities}" ] && [ "${url#https://}" != "${url}" ]; then
    host=${url#https://}
    host=${host##*@}
    host=${host%%/*}
    host=${host%:*}
    if printf '%s\n' "${host}" | grep -qE "^${name}\$"; then
        # Read as the interface's user, so a link there gives away nothing of root's.
        extra=$(runuser -u kubehenge -- head -c 1048576 "${R}/var/lib/kubehenge-headlamp/outbound-ca.pem")
        (
            umask 022
            {
                cat "${R}/etc/ssl/certs/ca-certificates.crt"
                printf '%s\n' "${extra}"
            } > "${bundle}.new"
        )
        mv "${bundle}.new" "${bundle}"
        cainfo="Acquire::https::${host}::CaInfo \"${bundle}\";"
    else
        usable=
    fi
fi

if [ -z "${usable}" ]; then
    rm -f "${conf}" "${out}"
    exit 0
fi
(
    umask 077
    {
        printf 'Acquire::http::Proxy "%s";\nAcquire::https::Proxy "%s";\n' "${url}" "${url}"
        [ -z "${cainfo}" ] || printf '%s\n' "${cainfo}"
        direct
    } > "${out}.new"
)
mv "${out}.new" "${out}"
ln -sfn "${out}" "${conf}"
# A unit of its own, so that a proxy saved while it runs is still picked up. It fails while one
# already runs.
# shellcheck disable=SC2310 # as above
installed || systemd-run --quiet --no-block --collect --unit=kubehenge-unattended-upgrades sh "$0" install || true

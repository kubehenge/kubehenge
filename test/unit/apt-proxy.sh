#!/bin/sh
# Unit test of appliance/apt-proxy.sh: what apt gets of the proxy saved in Setup, and when
# unattended-upgrades is installed. apt, dpkg, systemd and flock are stand-ins.
#
#   test/unit/apt-proxy.sh
set -eu

here=$(dirname "$0")
script=${here}/../../appliance/apt-proxy.sh
work=$(mktemp -d)
trap 'rm -rf "${work}"' EXIT

mkdir -p "${work}/bin" "${work}/etc/apt/apt.conf.d" "${work}/var/lib/kubehenge" "${work}/run"
printf '#!/bin/sh\n[ -e "%s/installed" ] && echo "install ok installed"\n' "${work}" > "${work}/bin/dpkg-query"
printf '#!/bin/sh\necho "$*" >> "%s/started"\n' "${work}" > "${work}/bin/systemd-run"
printf '#!/bin/sh\necho "$*" >> "%s/apt-get"\n' "${work}" > "${work}/bin/apt-get"
printf '#!/bin/sh\n' > "${work}/bin/flock"
chmod +x "${work}"/bin/*
export PATH="${work}/bin:${PATH}" KUBEHENGE_ROOT="${work}"

env_file=${work}/var/lib/kubehenge/headlamp-proxy.env
conf=${work}/etc/apt/apt.conf.d/81kubehenge-proxy
fail() {
    echo "FAIL: $*" >&2
    exit 1
}

: > "${work}/etc/apt/apt.conf.d/80kubehenge-proxy"
url=http://user:p%40ss%22@proxy.example:3128
printf 'HTTPS_PROXY=%s\nHTTP_PROXY=%s\n' "${url}" "${url}" > "${env_file}"
sh "${script}"
grep -qxF "Acquire::http::Proxy \"${url}\";" "${conf}" || fail "apt did not get the saved proxy"
grep -qxF "Acquire::https::Proxy \"${url}\";" "${conf}" || fail "apt did not get the saved proxy for https"
grep -q ' install$' "${work}/started" || fail "a saved proxy did not start the missing install"

sh "${script}" install
grep -q -e '-y install unattended-upgrades' "${work}/apt-get" || fail "unattended-upgrades was not installed"
[ -s "${work}/etc/apt/apt.conf.d/20auto-upgrades" ] || fail "the daily runs were not switched on"

for bad in 'http://proxy.example:3128";APT::Update::Pre-Invoke {"id";};"' 'http://proxy.example:3128 x' 'file:///etc/shadow'; do
    printf 'HTTPS_PROXY=%s\n' "${bad}" > "${env_file}"
    sh "${script}"
    [ ! -e "${conf}" ] || fail "apt got ${bad}"
done

printf 'HTTPS_PROXY=%s\n' "${url}" > "${env_file}"
sh "${script}"
: > "${env_file}"
sh "${script}"
[ ! -e "${conf}" ] || fail "a removed proxy stayed with apt"
[ -e "${work}/etc/apt/apt.conf.d/80kubehenge-proxy" ] || fail "the installer's proxy went too"

rm "${work}/started"
: > "${work}/installed"
printf 'HTTPS_PROXY=%s\n' "${url}" > "${env_file}"
sh "${script}"
[ ! -e "${work}/started" ] || fail "an installed unattended-upgrades was installed again"
echo "apt-proxy.sh: passed"

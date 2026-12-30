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

share=${work}/usr/local/share/kubehenge/appliance
units=${work}/etc/systemd/system
mkdir -p "${work}/bin" "${work}/etc/apt/apt.conf.d" "${work}/var/lib/kubehenge" "${work}/run" "${share}" "${units}" \
    "${work}/etc/ssl/certs" "${work}/var/lib/kubehenge-headlamp"
echo path > "${share}/kubehenge-headlamp-env.path"
echo service > "${share}/kubehenge-headlamp-env.service"
echo system-ca > "${work}/etc/ssl/certs/ca-certificates.crt"
echo site-ca > "${work}/var/lib/kubehenge-headlamp/outbound-ca.pem"
printf '#!/bin/sh\n[ -e "%s/installed" ] && echo "install ok installed"\n' "${work}" > "${work}/bin/dpkg-query"
printf '#!/bin/sh\necho "$*" >> "%s/started"\n' "${work}" > "${work}/bin/systemd-run"
printf '#!/bin/sh\necho "$*" >> "%s/apt-get"\n' "${work}" > "${work}/bin/apt-get"
printf '#!/bin/sh\n' > "${work}/bin/flock"
printf '#!/bin/sh\n' > "${work}/bin/sleep"
printf '#!/bin/sh\necho "$*" >> "%s/systemctl"\n' "${work}" > "${work}/bin/systemctl"
printf '#!/bin/sh\nshift 3\nexec "$@"\n' > "${work}/bin/runuser"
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
# A start after the 0.6.x updater, which left the units out.
sh "${script}" start
[ -s "${units}/kubehenge-headlamp-env.path" ] && [ -s "${units}/kubehenge-headlamp-env.service" ] || fail "the watch was not put in place"
grep -q 'enable .*kubehenge-headlamp-env.path' "${work}/systemctl" || fail "the watch was not switched on"
! grep -q restart "${work}/systemctl" || fail "a start restarted something"

printf '# deb http://old.corp.example x\ndeb http://deb.corp.example:8080/debian trixie main\n' > "${work}/etc/apt/sources.list"
printf 'HTTPS_PROXY=HTTP://proxy.example:3128\nNO_PROXY=mirror.lan,.corp.example,10.0.0.0/8,bad";x\n' > "${env_file}"
sh "${script}"
grep -qxF 'Acquire::http::Proxy "http://proxy.example:3128";' "${conf}" || fail "an upper-case scheme was dropped"
grep -qxF 'Acquire::http::Proxy::mirror.lan "DIRECT";' "${conf}" || fail "an excepted host goes through the proxy"
grep -qxF 'Acquire::https::Proxy::deb.corp.example "DIRECT";' "${conf}" || fail "a source under an excepted domain goes through the proxy"
! grep -q -e 'old.corp' -e '10\.0' -e bad "${conf}" || fail "apt got more exceptions than asked"

printf 'HTTPS_PROXY=https://u:p@proxy.example:3129\nSSL_CERT_FILE=x\n' > "${env_file}"
sh "${script}"
grep -q '^Acquire::https::proxy.example::CaInfo ' "${conf}" || fail "apt was not told the proxy's authorities"
[ "$(grep -c -e system-ca -e site-ca "${share}/apt-proxy-ca.pem")" = 2 ] || fail "the authorities are incomplete"

rm "${work}/installed" "${work}/apt-get"
printf '#!/bin/sh\necho "$*" >> "%s/apt-get"\nexit 100\n' "${work}" > "${work}/bin/apt-get"
! sh "${script}" install || fail "a failing install passed"
[ "$(grep -c update "${work}/apt-get")" = 10 ] || fail "the install was not tried ten times"
echo "apt-proxy.sh: passed"

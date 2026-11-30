#!/bin/sh
# Unit test of how appliance/install.sh reads the HTTP proxy of Proxmox VE's datacenter options
# (datacenter.cfg, http_proxy): which line it takes, what it prints, and when the environment's own
# proxy wins. It runs the script's own two functions, so it needs no Proxmox VE.
#
#   test/unit/install-proxy.sh
# Command substitutions in the checks hide return values on purpose: check compares their text.
# shellcheck disable=SC2312
set -eu

here=$(dirname "$0")
script=${here}/../../appliance/install.sh
work=$(mktemp -d)
trap 'rm -rf "${work}"' EXIT

passes=0 failures=0
# check <what> <expected> <got>
check() {
    if [ "$2" = "$3" ]; then
        passes=$((passes + 1))
    else
        printf 'FAIL: %s: expected [%s], got [%s]\n' "$1" "$2" "$3"
        failures=$((failures + 1))
    fi
}

# The two functions, as the script has them.
sed -n '/^proxy_label() {/,/^}/p;/^read_download_proxy() {/,/^}/p' "${script}" > "${work}/functions.sh"
[ -s "${work}/functions.sh" ] || {
    echo "FAIL: install.sh has no read_download_proxy"
    exit 1
}

# read <file content> <env>: what read_download_proxy leaves in download_proxy, and what it said.
read_with() {
    printf '%s' "$1" > "${work}/datacenter.cfg"
    (
        unset http_proxy https_proxy HTTPS_PROXY
        [ -z "${2:-}" ] || eval "export $2"
        # shellcheck disable=SC1091 # written above
        . "${work}/functions.sh"
        read_download_proxy "${work}/datacenter.cfg" > "${work}/said"
        # shellcheck disable=SC2154 # set by the function
        printf '%s' "${download_proxy}"
    )
}

check 'a proxy line' 'http://proxy.example.org:3128' "$(read_with 'keyboard: de
http_proxy: http://proxy.example.org:3128
console: html5
')"
check 'trailing blanks' 'http://proxy.example.org:3128' "$(read_with 'http_proxy: http://proxy.example.org:3128  
')"
check 'the first line wins' 'http://one.example.org:3128' "$(read_with 'http_proxy: http://one.example.org:3128
http_proxy: http://two.example.org:3128
')"
check 'no proxy line' '' "$(read_with 'keyboard: de
')"
check 'a commented line' '' "$(read_with '#http_proxy: http://proxy.example.org:3128
')"
check 'an empty value' '' "$(read_with 'http_proxy:
')"
check 'the environment wins' '' "$(read_with 'http_proxy: http://proxy.example.org:3128
' https_proxy=http://env.example.org:3128)"
check 'the environment wins in capitals' '' "$(read_with 'http_proxy: http://proxy.example.org:3128
' HTTPS_PROXY=http://env.example.org:3128)"

read_with 'http_proxy: http://user:secret@proxy.example.org:3128/path
' > /dev/null
check 'what it says' 'kubehenge: downloading through http://proxy.example.org:3128, the HTTP proxy of the datacenter options' "$(cat "${work}/said")"
check 'a missing file' '' "$(
    unset http_proxy https_proxy HTTPS_PROXY
    # shellcheck disable=SC1091 # written above
    . "${work}/functions.sh"
    read_download_proxy "${work}/absent.cfg"
    # shellcheck disable=SC2154 # set by the function
    printf '%s' "${download_proxy}"
)"

printf '%s checks passed, %s failed\n' "${passes}" "${failures}"
[ "${failures}" -eq 0 ]

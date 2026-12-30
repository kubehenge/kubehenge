#!/bin/sh
set -eu

dir=${1:-/var/log/kubehenge}
mark='--- kubehenge boot log: '
lines=200
width=1024

umask 077
mkdir -p "${dir}"
joined() {
    systemctl is-active --quiet cloud-final.service || return 1
    for unit in kubelet rke2-server rke2-agent k3s k3s-agent; do
        if systemctl is-active --quiet "${unit}.service"; then
            return 0
        fi
    done
    return 1
}
marker=${dir}/.boot.log.joined
bootid=$(cat /proc/sys/kernel/random/boot_id 2> /dev/null || true)
slow=false
# shellcheck disable=SC2310 # a failure is read as not joined, which copies.
if joined 2> /dev/null; then
    slow=true
    if [ -n "${bootid}" ] && [ "$(cat "${marker}" 2> /dev/null || true)" = "${bootid}" ] && [ -n "$(find "${marker}" -mmin -5 2> /dev/null || true)" ]; then
        exit 0
    fi
fi
next=${dir}/.boot.log.next
journal() {
    name=$1
    shift
    printf '%s%s\n' "${mark}" "journal of ${name}"
    journalctl --boot "$@" --lines "${lines}" --no-pager --output short-iso 2>&1 | cut -b "1-${width}"
}
{
    journal cloud-init --unit 'cloud-init*' --unit cloud-config --unit cloud-final
    for unit in NetworkManager containerd kubelet rke2-server rke2-agent k3s k3s-agent; do
        if systemctl cat "${unit}.service" > /dev/null 2>&1; then
            journal "${unit}" --unit "${unit}"
        fi
    done
} > "${next}"
mv -f "${next}" "${dir}/boot.log"
if [ "${slow}" = true ]; then
    printf '%s\n' "${bootid}" > "${marker}"
fi

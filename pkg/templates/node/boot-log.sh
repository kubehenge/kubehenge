#!/bin/sh
# Copies the end of the journals of the units a node boots and joins its cluster with into one plain
# file, which the QEMU guest agent hands out to Kubehenge with no more than VM.GuestAgent.FileRead:
# the journal itself is binary, and reading it otherwise takes running commands in the VM.
# kubehenge-boot-log.timer runs it from boot on. Each journal follows a line of its own, the mark
# and the journal's name, as Kubehenge's controller splits them. While the node boots and joins it
# copies every run. Once cloud-init has finished and the cluster's agent runs, it copies at most
# every five minutes within one boot, and the first run of each boot always copies. Any check that
# fails or is unsure copies.
#
#   boot-log.sh [<directory>]
set -eu

dir=${1:-/var/log/kubehenge}
mark='--- kubehenge boot log: '
lines=200
# Lines are cut to this many bytes, so the file stays within one read through the agent, however
# long a unit's lines are, and the file is replaced whole rather than grown, so it needs no rotation.
width=1024

umask 077
mkdir -p "${dir}"
# joined: boot has finished and the node's agent runs.
joined() {
    systemctl is-active --quiet cloud-final.service || return 1
    for unit in kubelet rke2-server rke2-agent k3s k3s-agent; do
        if systemctl is-active --quiet "${unit}.service"; then
            return 0
        fi
    done
    return 1
}
# The marker holds the boot id of the last copy made once joined, and is written only after a copy.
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
# journal <name> <journalctl's unit options>...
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

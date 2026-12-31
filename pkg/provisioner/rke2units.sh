#!/bin/sh
# Puts RKE2's units where systemd reads them at boot, on a node whose image does not do that itself.
{
    set -eu
    R=${R:-}

    if [ "$(systemctl is-enabled kubehenge-rke2.service 2> /dev/null)" = enabled ]; then
        echo "the node image reads the units again at boot"
        exit 0
    fi
    exec 9>> "${R}/var/lib/kubehenge-restore.lock"
    flock -n 9 || {
        echo "an etcd restore holds the node" >&2
        exit 1
    }

    for unit in rke2-server.service rke2-agent.service; do
        from=${R}/usr/local/lib/systemd/system/${unit}
        to=${R}/etc/systemd/system/${unit}
        if [ -f "${from}" ] && [ ! -e "${to}" ] && [ ! -L "${to}" ]; then
            cp "${from}" "${to}.new"
            mv "${to}.new" "${to}"
            restorecon "${to}"
            echo "copied ${unit}"
        fi
    done
    systemctl daemon-reload
    for unit in rke2-server.service rke2-agent.service; do
        [ "$(systemctl is-enabled "${unit}" 2> /dev/null)" = enabled ] || continue
        systemctl reenable "${unit}"
        systemctl is-active --quiet "${unit}" || systemctl start --no-block "${unit}"
    done
} < /dev/null

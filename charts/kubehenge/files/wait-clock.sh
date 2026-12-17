#!/bin/sh
# A host clock hours off makes the node sign certificates that every component refuses once chrony corrects it.
set -u
systemctl restart systemd-modules-load.service
systemctl restart chronyd
if timeout 190 chronyc waitsync 18 0.1 0 10 > /dev/null; then
    exit 0
fi
message="clock not synced: chrony trusted neither a time server nor the host clock (/dev/ptp0) within three minutes. Check that the nodes reach their time servers on UDP 123, that the VM has /dev/ptp0 and that the Proxmox VE host's clock is right."
echo "${message}" >&2
logger -p user.err -t kubehenge "${message}"
echo "kubehenge: ${message}" > /dev/console 2> /dev/null || true
exit 1

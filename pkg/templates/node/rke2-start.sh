#!/bin/sh
set -eu

# RKE2's units are in /usr/local, a link into /var here, which systemd reads before it mounts /var:
# without a second reading a node does not start RKE2 after a reboot.
systemctl daemon-reload
for unit in rke2-server.service rke2-agent.service; do
    # A disabled or masked unit stays stopped: an etcd restore disables it on purpose.
    [ "$(systemctl is-enabled "${unit}" 2> /dev/null)" != enabled ] || systemctl start --no-block "${unit}"
done

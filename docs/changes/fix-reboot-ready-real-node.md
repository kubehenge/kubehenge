### Fixed

- **Host reboots:** the answer whether a Proxmox VE node may reboot now places each management etcd member on the node its VM really runs on, read as the signed-in user, so a VM moved by HA or by hand no longer lets a reboot stop the management cluster.

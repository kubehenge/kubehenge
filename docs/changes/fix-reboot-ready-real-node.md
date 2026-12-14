### Fixed

- **Host reboots:** the reboot-ready answer now places each management etcd member on the node its VM really runs on. A VM moved by HA or by hand no longer lets a reboot stop the management cluster.

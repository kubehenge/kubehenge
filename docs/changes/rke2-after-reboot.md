### Fixed

- **RKE2 nodes after a reboot:** RKE2 did not start again on a rebooted node. New builds of the node templates start it.
- **Running RKE2 clusters:** where etcd restore through the guest agent is on, the controller repairs their nodes without replacing a machine. A node that is already down comes back by itself.

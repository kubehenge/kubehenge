### Fixed

- **RKE2 after a reboot:** on AlmaLinux and Rocky Linux nodes, RKE2 did not start again. Nodes from new template builds start it ([node image refresh](clusters.md#node-image-refresh)).
- **Running RKE2 clusters:** with [etcd restores](install-settings.md#etcd-restores) on, the appliance's default, each node is repaired in place. A node already down comes back if its VM runs.
- **RKE2 without etcd restores:** until new machines replace the old ones, run `systemctl daemon-reload` and `systemctl start rke2-server` on a rebooted node. On a worker, start `rke2-agent`.

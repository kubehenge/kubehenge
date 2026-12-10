### Fixed

- **Etcd snapshots:** a deleted cluster's snapshots on the backup volume no longer fill it for good. A month after the cluster is gone, all but its newest snapshot are deleted, and the newest stays until it is deleted by hand.

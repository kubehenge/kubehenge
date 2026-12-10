### Fixed

- **Etcd snapshots:** a deleted cluster's snapshots no longer fill the backup volume for good. A month after deletion, all but the newest are removed, and that one stays until you delete it.

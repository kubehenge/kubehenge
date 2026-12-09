### Fixed

- **Recovering the management cluster:** when every node was lost, the recovery no longer waits ten minutes for the backup volume's store, which cannot start without etcd, before it restores the appliance's own copy.

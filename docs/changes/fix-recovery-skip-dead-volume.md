### Fixed

- **Recovering the management cluster:** after losing every node, the recovery restores the appliance's own copy at once. It no longer waits ten minutes for the backup volume's store, which needs etcd.

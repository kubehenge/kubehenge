### Fixed

- **Deleting a cluster:** a deletion held only by the removal of its etcd snapshots on the backup volume now gets the `DeletionStalled` condition after 20 minutes. It names the wait and the error that keeps failing, in the interface, the cluster list and `kubehenge cluster status`.

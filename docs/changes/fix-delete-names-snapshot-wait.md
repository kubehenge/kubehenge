### Fixed

- **Deleting a cluster:** a deletion held only by removing its etcd snapshots now gets `DeletionStalled` after 20 minutes. It names the wait and the failing error in the interface, the list and the CLI.

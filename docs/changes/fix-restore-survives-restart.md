### Fixed

- **Etcd restore:** a controller restart during a restore no longer leaves the cluster paused or loses a reset's copy of etcd, and the restore's leftover files and receiving pod are removed.

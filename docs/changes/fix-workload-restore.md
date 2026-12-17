### Fixed

- **etcd snapshots:** once a minor upgrade of the control plane completes, one snapshot is taken at once. A snapshot is labelled with the oldest version running.
- **etcd snapshots:** snapshots already in the target stay listed, downloadable and restorable in the interface and CLI after snapshots are switched off.
- **etcd snapshots:** an object left without its checksum by a failed upload is no longer counted among those kept, and is deleted by the next prune.
- **etcd restore:** a single control-plane VM that is off now says to start it in Proxmox VE and ask again.
- **Docs:** the kubectl form of a snapshot restore, the steps to bring back a deleted cluster and what happens to volumes after a restore.

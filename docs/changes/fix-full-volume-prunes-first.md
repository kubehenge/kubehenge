### Fixed

- **Etcd snapshots:** a cluster on a nearly full backup volume now deletes its snapshots beyond `keep` before the snapshot is refused, so lowering `keep` frees room at the next try.

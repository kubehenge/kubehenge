### Fixed

- **Backups:** a nearly full backup volume now deletes its oldest snapshots beyond `keep` minus one to make room for the new one, so lowering `keep` frees it.
- **Backups:** the backup volume's store removes upload files a killed pod left behind, and no longer leaves an object without its metadata.
- **Management cluster:** its etcd now gets the 8 GiB quota and hourly compaction that other clusters have, instead of etcd's 2 GiB default.

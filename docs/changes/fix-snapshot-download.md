### Fixed

- **etcd snapshots:** downloads are whole again, where they were cut short and reported as done. Download any snapshot saved with an earlier release again.
- **etcd snapshots:** a download from the backup volume that takes more than a few minutes is no longer cut off when the volume goes back to sleep.

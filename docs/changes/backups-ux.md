### Added

- **Backups list:** `kubehenge cluster backups list NAME` shows a cluster's Velero backups, as a table or with `-o json` or `-o yaml`.

### Changed

- **Options:** Volume snapshots, Istio and the other switches are Turn on and Turn off buttons that stage like every Edit. Upgrade Talos is disabled with "No newer release".
- **Time zone:** the backups and automatic upgrades dialogs share one field that searches the list.
- **Backups schedule:** a daily backup takes a time of day. A cluster whose backups run shows its access key as set.
- **Backups page:** Back up now, Restore and Delete show why they are disabled beside them. Set up backups says why it cannot open.
- **Delete backup:** one backup is deleted with a plain confirm.
- **Defragment etcd:** asks once before it runs.
- **Restore:** Limit by type is a list of common kinds to tick.
- **Cards:** the spec download sits with the backup summary, and the snapshots table sits in the etcd snapshots card.

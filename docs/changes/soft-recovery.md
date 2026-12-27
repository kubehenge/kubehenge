### Added

- Download the snapshot key, or run `kubehenge appliance etcd-backups key`. It opens the snapshots of the current target and of the backup volume, so download it again after changing the target.

### Changed

- An export offers a generated passphrase, in view and ready to copy. `kubehenge appliance export` prints one on standard error when given none.

### Fixed

- An appliance off for over 30 days reaches its management cluster again by itself. With a required passphrase, press **Reconnect…** or run `kubehenge appliance reconnect`.

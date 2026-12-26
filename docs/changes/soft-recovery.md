### Added

- Download the snapshot key, which opens the management cluster's etcd snapshots should the appliance and its exports be lost. Also `kubehenge appliance etcd-backups key`.

### Changed

- An export offers a generated passphrase, in view and ready to copy. `kubehenge appliance export` prints one when given none.

### Fixed

- An appliance off for over 30 days reaches its management cluster again by itself. With a required passphrase, press **Reconnect…** or run `kubehenge appliance reconnect`.

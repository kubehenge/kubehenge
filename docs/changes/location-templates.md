### Added

- **Templates per location:** `kubehenge template create --location` and `template refresh --location` build on a further Proxmox VE, with its builder token and storage.
- **Templates per location:** a cluster on a location uses only its templates. The refresh, upgrades and template repair work for each location, and an unreachable one holds only its own.

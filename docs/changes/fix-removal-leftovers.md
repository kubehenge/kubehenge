### Fixed

- **Removal lists:** `proxmox_objects`, the install check and the uninstall guide name every user, group and role the module makes, including `kubehenge-tokens`, and the backup volume's VM.
- **Automatic upgrades off:** the answer names the user and roles it could not delete, and the guide names the four upgrader roles.
- **Cluster delete:** the storages of a cluster's extra StorageClasses are swept too.
- **HA:** a cluster gone from Kubernetes has its HA resources and rules taken out of Proxmox VE.

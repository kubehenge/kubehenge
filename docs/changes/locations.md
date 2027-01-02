### Added

- **Locations:** a Location object adds a further Proxmox VE installation, and a cluster's variable `location` places the cluster on it. Without one, everything stays on the first.
- **Locations:** clusters on a further location are looked after there, with its accounts, firewall, HA, restores and volumes.

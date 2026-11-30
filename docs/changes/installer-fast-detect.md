### Changed

- **Installer:** its "Detecting this node" step takes a few seconds instead of 20 to 40. It runs its Proxmox VE commands at once and reads the Proxmox VE version from the package database instead of starting `pveversion`.

### Changed

- The installer's "Detecting this node" step runs its independent Proxmox VE commands at once and takes a few seconds instead of 20 to 40. It reads the Proxmox VE version from the package database instead of starting `pveversion`.

### Changed

- **Installer CA:** it refuses the node's own certificate given as the Proxmox VE CA, and asks for the CA that signed it.
- **Installer cancel:** a cancel while Proxmox VE creates the container says so. The hint to remove the container shows only when one is left.

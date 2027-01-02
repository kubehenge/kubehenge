### Fixed

- **Deleting machines:** when Proxmox VE fails to answer about a VM's cloud-init ISO, deleting or unmounting it is tried again. Before, the ISO could stay on the storage.

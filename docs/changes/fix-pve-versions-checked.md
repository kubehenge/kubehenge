### Fixed

- **Proxmox VE versions:** the installer and the management cluster's setup now check every online node, and refuse with the node's name while one runs a release older than Proxmox VE 9. Before, only the node the installer ran on was checked.

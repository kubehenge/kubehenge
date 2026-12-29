### Fixed

- Cancelling a setup no longer leaves roles behind that stop the next one. A cancel now waits while the Proxmox VE users, roles and permissions are created.
- A setup cut off while installing no longer blocks later ones with "cannot re-use a name" or a Talos image that already exists. The image is now named after the cluster and node.

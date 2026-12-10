### Fixed

- **Setup:** the cloud-init images start on the one shared storage that holds ISOs, when the Proxmox VE cluster has one, so a cluster VM that restarts or migrates to another node finds its ISO.

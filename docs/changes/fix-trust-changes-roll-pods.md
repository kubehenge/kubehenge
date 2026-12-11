### Fixed

- **Proxmox VE token or CA:** a new CA or token now restarts the controller, the management cluster's CSI plugin and each cluster's cloud controller manager and CSI plugin, which read them once.
- **Cluster tokens:** a cluster's token that an administrator gave an expiry or privilege separation is made again, as a missing one is.

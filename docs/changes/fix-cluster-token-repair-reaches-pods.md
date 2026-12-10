### Fixed

- **Cluster tokens:** a cluster's Proxmox VE token that was deleted and made again, disabled or expired is replaced within about 10 minutes, and the cloud controller manager and CSI plugin restart with the new one instead of keeping the refused secret.

### Fixed

- **Proxmox VE errors:** with several nodes, Cluster API could take an error such as a proxy's 503 for success, and leave a VM behind. It now sees a failure and tries again.

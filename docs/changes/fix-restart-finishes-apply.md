### Fixed

- **Restarts:** a restart of the interface after an apply no longer leaves the clusters in Proxmox VE HA or automatic upgrades off, and a restart of the controller after a VM's zone move no longer skips the CSI plugin's restart. The next signed-in request finishes the first, the Node's `kubehenge.dev/csi-restart-due` annotation the second.

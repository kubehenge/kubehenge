### Fixed

- **Proxmox VE load:** at many clusters the controller reads far less from the Proxmox VE API. The placer reads each VM's interface size once and again after ten minutes, loops that list the VMs share one list for five seconds, and a read ends after 30 seconds instead of five minutes. Anything that deletes, replaces or releases a VM still reads the list fresh.

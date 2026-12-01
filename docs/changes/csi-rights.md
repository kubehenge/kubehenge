### Fixed

- **Volume copies for snapshots, restores and clones:** the copy's task is now found. The proxy sent the task's name with its "!" escaped twice, so Proxmox VE answered "no such task" and the claim stayed unbound.

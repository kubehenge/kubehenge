### Fixed

- **Volumes:** a volume owner VM renamed or moved out of its pool by hand is put back, not replaced. Holder VMs renamed by hand are found by their tag and named again.
- **Clusters:** a storage deleted in Proxmox VE now sets `StorageUnavailable` with the reason `Missing`. `VMsNotRunning` names a stopped VM's bridge that its node no longer has.

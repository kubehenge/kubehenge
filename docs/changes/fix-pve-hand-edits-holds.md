### Fixed

- **Clusters:** a VM stopped by hand, or locked by a backup, restore or migration, now keeps its machine from replacement for up to the host outage grace. The `VMsNotRunning` message says when.
- **Clusters:** a VM moved out of its cluster's pool now shows as `VMLeftPool` and keeps its machine from replacement for up to the host outage grace.
- **Templates:** a copy of a template that keeps its tags now shows as `TemplateDuplicate`, naming both VMs.

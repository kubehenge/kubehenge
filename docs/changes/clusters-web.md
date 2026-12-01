### Changed

- **Cluster pages:** pool menus, Backups and the etcd limit stay off with their reason mid-upgrade. Row menus open upwards at the window's bottom.
- **Options:** each row says in a few words what it does, and switching a setting back drops it from the plan.
- **Runs:** a run without a log says so.
- **No workers left:** scaling every pool to zero warns in the interface and through kubectl, and needs accepting. `kubehenge cluster scale` prints the same warning.

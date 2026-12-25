### Changed

- A restore offers the namespaces the cluster has now as checkboxes and shows the backup's item count.
- The fleet list marks a cluster without backups with a warning.
- The command palette's restore opens the dialog for the newest backup.
- The Options page lines up its Edit buttons.

### Fixed

- Schedules that name no time zone now show the site's zone instead of UTC.
- etcd snapshots show Overdue, in amber, when the first one is long past due.
- Edit GitOps marks a field only once you have changed something, and Edit placement says what is missing.

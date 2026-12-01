### Added

- **CLI dry run:** every `kubehenge cluster` command that changes a cluster takes `--dry-run`, which prints the interface's plan, its steps and warnings, and changes nothing.
- **CLI cluster settings:** `cluster addon enable` and `disable`, `cluster backup-schedule`, `cluster pool set --cores --memory-gib --disk-gib --cluster-size` and `cluster machine boot-log` do what the interface does.

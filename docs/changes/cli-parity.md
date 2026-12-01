### Added

- **CLI dry run:** every `kubehenge cluster` command that changes a cluster takes `--dry-run`, which prints the interface's plan, its steps and warnings, and changes nothing.
- **CLI cluster settings:** `cluster addon enable` and `disable`, `cluster backup-schedule`, `cluster pool set` with machine sizes, and `cluster machine boot-log` do what the interface does.
- **CLI management settings:** `appliance settings` lists and sets every setting of **All settings**, and `appliance notifications` manages the notification targets.
- **CLI whole settings:** `appliance settings get` prints every management setting as YAML or JSON. `appliance settings apply -f FILE` saves an edited file through the interface's checks.

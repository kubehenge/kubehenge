### Added

- **CLI dry run:** every `kubehenge cluster` command that changes a cluster takes `--dry-run`, which prints the interface's plan, its steps and warnings, and changes nothing.
- **CLI cluster settings:** `cluster addon enable` and `disable`, `cluster backup-schedule`, `cluster pool set --cores --memory-gib --disk-gib --cluster-size` and `cluster machine boot-log` do what the interface does.
- **CLI management settings:** `appliance settings` lists every setting of **All settings**, `appliance settings set` sets the scalar, list and on-or-off ones, and `appliance notifications list`, `set` and `delete` manage the notification targets.
- **CLI whole settings:** `appliance settings get` prints every management setting, nested ones included, as YAML or JSON, and `appliance settings apply -f FILE` saves an edited file through the interface's checks, with `--dry-run` listing the changed fields.

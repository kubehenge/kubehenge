### Fixed

- **CLI:** `release pin` without `--yes` and `boot-log --refresh` with no answer from the controller now exit non-zero and say why.
- **CLI:** `cluster list --node` with no match prints an empty list and exits 0. `cluster delete` of a cluster already gone, and an upgrade to the version it runs, say so and exit 0.
- **CLI:** `appliance settings set` applies nothing when no setting differs. `cluster upgrade` and the certificate commands refuse at once when standard input is no terminal and `--yes` is missing.
- **CLI:** a restore or recreate rides out failed polls for 5 minutes. `--timeout` sets the wait of `etcd-backups take` and `restore`, and of `boot-log --refresh`.
- **CLI:** warnings, the upgrade's list and question and a run's log go to standard error. Ctrl+C and SIGTERM print one line and exit 130 and 143.

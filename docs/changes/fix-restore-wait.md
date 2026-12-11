### Fixed

- **CLI:** `cluster etcd-snapshots restore` follows the restore until it ends and exits non-zero with the reason on failure. `--no-wait` returns at once, as before.

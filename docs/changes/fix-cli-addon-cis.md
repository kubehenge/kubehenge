### Fixed

- **CLI:** `cluster addon enable`, `cluster addon disable` and `cluster backup-schedule` work on a cluster that sets a single value or a list, such as CIS hardening or allowed nodes. They failed to read such a cluster.

### Before you upgrade

- Backups, snapshots and stored specs fail on an appliance installed with an earlier release, which cannot read its old keys. Install the appliance and the management cluster fresh.

### Changed

- **Backups:** snapshots and specs are now encrypted to age post-quantum keys, and extra recipients must use one (`age1pq1...`).

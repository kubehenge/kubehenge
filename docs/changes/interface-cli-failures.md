### Fixed

- **Setup:** a time zone check that gets no answer no longer marks the zone wrong or blocks the form. Only a refusal does.
- **CLI:** `appliance etcd-backups take` and `template create` ask again after a failed poll, and say the snapshot or build goes on when they stop.
- **CLI:** a write that times out says the request may still be running and to check before running it again.
- **Interface:** a dialog cannot be closed while its write runs. A write that gets no answer says it may still be running.

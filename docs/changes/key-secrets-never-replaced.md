### Fixed

- **Backups and encryption:** a deleted key Secret no longer gets a new key made over it. The cluster is held with a condition and an event until the Secret is restored.

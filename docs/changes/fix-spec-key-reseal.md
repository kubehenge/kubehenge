### Added

- **Recovery key:** `kubehenge appliance spec-key rotate` replaces the key that opens stored specs' Secrets and re-seals every spec. A stopped run is finished by the next.

### Fixed

- **Spec recipients:** removing an extra recipient in the backup settings now re-seals the stored specs, so the removed key no longer opens them.

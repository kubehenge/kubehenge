### Added

- **Recovery key:** `kubehenge appliance spec-key rotate` and a **Replace key** button replace the key for stored specs' Secrets and re-seal every spec.
- **Export:** an export taken during a rotation carries both keys, so the next run finishes it.

### Fixed

- **Spec recipients:** removing an extra recipient in the backup settings now re-seals the stored specs, so the removed key no longer opens them.

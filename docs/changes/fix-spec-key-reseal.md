### Added

- **Recovery key:** `kubehenge appliance spec-key rotate` and a **Replace key** button replace the key for stored specs' Secrets and re-seal every spec.
- **Export:** an export taken during a rotation carries both keys, so the next run finishes it.

### Fixed

- **Spec recipients:** removing an extra recipient in the backup settings now re-seals the stored specs, so the removed key no longer opens them.
- **Recovery key:** a spec stored while the key is replaced is sealed to the new key. A stored spec that no known key opens is skipped and listed, so it no longer keeps the old key.
- **Import:** an export older than the last key replacement still imports, and says how many stored specs cannot be opened. A newer export is needed.

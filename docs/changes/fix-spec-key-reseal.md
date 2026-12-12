### Added

- **Recovery key:** `kubehenge appliance spec-key rotate` and a **Replace key** button replace the key for stored specs' Secrets and re-seal every spec.
- **Export:** an export taken during a rotation carries both keys, so the next run finishes it.

### Fixed

- **Spec recipients:** removing an extra recipient re-seals the stored specs, so the removed key no longer opens them. If that fails, send the same request again.
- **Recovery key:** a spec stored while the key is replaced is sealed to the new key. A spec no known key opens is skipped and listed, and the old key is kept while it holds Secrets only that key opens.
- **Import:** an export older than the last key replacement still imports, and says how many stored specs cannot be opened. A newer export is needed.

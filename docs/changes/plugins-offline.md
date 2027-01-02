### Added

- **Plugins without internet:** `kubehenge plugin export` writes one file that **Install from file** takes, and lists what to mirror. [Without internet](plugins.md#without-internet).
- **Plugin review:** an unreachable chart comes from its mirror, and one that cannot be read no longer stops an install. [Without internet](plugins.md#without-internet).

### Changed

- **Chart mirrors:** a mirror of a host only a plugin uses gets a warning instead of a refusal. [Mirroring the charts](clusters.md#mirroring-the-charts).

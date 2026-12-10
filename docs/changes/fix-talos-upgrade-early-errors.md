### Fixed

- **Talos upgrades:** an upgrade that cannot reach Image Factory, or read or use the cluster's talosconfig, is now tried four times and then reported as failed with its reason, instead of showing "Upgrading" for ever.

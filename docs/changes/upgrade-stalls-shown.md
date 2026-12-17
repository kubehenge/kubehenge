### Fixed

- **Upgrades:** a stalled or held upgrade can be fixed forward or taken back to the version the control planes run, whichever way it is started.
- **Upgrades:** a machine that stalls on a cluster nobody changed now raises `MachinesStalled`.
- **Runs:** an upgrade stays on the Runs list while it runs or is stalled.

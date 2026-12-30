### Changed

- A release that changes Proxmox VE roles now upgrades the management cluster with an administrator's next session, with no button to press.
- After a restore from a backup, the next administrator to sign in turns automatic upgrades back on. A required passphrase is still asked for.

### Fixed

- Renewing the token of a restored appliance no longer ends the token of another appliance.

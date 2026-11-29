### Changed

- Administration: Edit settings opens under a heading of its own with the cursor on it, and Apply again is no longer the primary button.
- The Appliance page says "Passphrase" for the switch, and shows Upgrades need the appliance as plain text, not as a fault.
- The Backups page says "Off" without a full stop, and the etcd backup dialog has shorter notes.
- The Templates page hides "(newest)" on a build that is older than the previous one, and says what a clone's start depends on. The Cloud-init image choice reads "First on the node", and the release field has a hint instead of a placeholder.
- The Certificates page names the CA by its common name, and the installer's certificate is "Installer certificate".
- Notifications: Send test is off while no target is set, the email port note shows while the server is typed in, and the button saves with "Save". The extra heading is gone.
- The Activity page shows the date and time of each entry, and "distribution" for a cluster's class.
- The messages about a token's certificate or missing privilege, and about etcd members not checked lately, are shorter.

### Fixed

- The demo's templates record their hardware, as real builds do, so the Hardware column is filled.

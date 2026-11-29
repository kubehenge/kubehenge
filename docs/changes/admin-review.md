### Changed

- **Administration:** Edit settings opens under a heading of its own with the cursor on it. Apply again is no longer the primary button.
- **Appliance:** the switch reads "Passphrase", and "Upgrades need the appliance" shows as plain text, not as a fault.
- **Backups:** "Off" has no full stop, and the etcd backup dialog has shorter notes.
- **Templates:** an older build is no longer marked "(newest)", and a note says what a clone's start depends on. The Cloud-init image choice reads "First on the node".
- **Certificates:** the page names the CA by its common name, and the installer's certificate is "Installer certificate".
- **Notifications:** Send test is off while no target is set, and the button reads "Save". The email port note shows while the server is typed in, and the extra heading is gone.
- **Activity:** each entry shows its date and time, and a cluster's class reads "distribution".
- **Health:** the messages about a token's certificate or missing privilege, and about etcd members not checked lately, are shorter.

### Fixed

- **Demo:** the templates record their hardware, as real builds do, so the Hardware column is filled.

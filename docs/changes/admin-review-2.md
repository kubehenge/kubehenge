### Changed

- **Administration, Management cluster:** the saved settings are grouped as the setup form groups them, show every setting, and link to Backups for the backup targets.
- **`kubehenge` help:** it says where to start, lists `install`, `login` and `cluster` first, and leaves out the maintainer's `release pins`.
- **`kubehenge version`:** prints the version, as `--version` does.
- **`kubehenge cluster list`:** states read as the interface's do, so Provisioned reads Available and an upgrade reads Upgrading.
- **`kubehenge login`:** asks for the password without showing it when none is given at a terminal.
- **`kubehenge install`:** its help says to run it as root on a Proxmox VE node.
- **`kubehenge cluster pool delete`:** removes a worker pool, as Delete pool does in the interface.
- **Administration, Notifications:** the URL fields check the address as typed and each target says what it sends.
- **Administration, Templates and Certificates:** the next build shows its zone and each certificate source says what it does.
- **Administration, Activity:** a cluster change reads "changed" before its settings, and times use 24 hours.
- **Palette and Appliance:** clusters rank first in the palette and the Passphrase setting says what it guards.
- **Credential forms:** each hidden value has a Show button beside its field.
- **Administration, Templates:** a refresh time with no zone set follows the appliance's own time zone, not UTC.

### Fixed

- **Administration, Management cluster:** saved settings no longer show values the setup form detected but never saved.
- **Administration, Health:** a late etcd record reads as an age, such as "2 hours ago", and says that rebooting waits for a fresh check.
- **`kubehenge login`:** an address that needs `http://` says so in place of Go's TLS error.
- **`kubehenge appliance health`:** its error no longer ends in two full stops.

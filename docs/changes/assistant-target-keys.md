### Added

- An assistant can ask to store or remove a backup target's key. A person enters the key, and the request names what is lost.
- An assistant can ask to set up the management cluster's etcd backups, with the target's key or one you enter.

### Fixed

- **AI assistants:** renewing the upgrade token now names the old token that is left in Proxmox VE.
- **AI assistants:** a new API token's request says when it has all your rights, and one without them can be asked for.
- **AI assistants:** a change of the management proxy says how many clusters replace their nodes.
- **AI assistants:** a proposed cluster takes no stored backup key while changing trusted settings is off.

### Before you upgrade

- "Key for etcd snapshots" is gone. Store each backup target's key again with **Edit** on the target, or etcd snapshots without a key of their own stop.

### Changed

- A backup target holds one key. Kubehenge's etcd snapshots and the management cluster's etcd backups take it unless given their own.
- A new cluster's backups can take the target's key with nothing typed. This needs the setup privileges, and the cluster's admins can read the key.

### Added

- `backups.sharedCredential` and `kubehenge appliance target-key` set the same through kubectl, GitOps and the CLI.

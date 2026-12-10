### Fixed

- **Volumes:** deleting a cluster's `<name>-proxmox-token` Secret no longer makes a second volume owner VM. The one in the cluster's pool is kept, and a `TokenReplaced` event says the token was made again.
- **Volume copies:** a record of a restored or cloned volume stays until its volume is deleted, and a skipped malformed record is logged with its name.

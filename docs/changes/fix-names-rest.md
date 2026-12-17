### Fixed

- **GitOps:** an Argo CD admin group with a space or comma is now taken, and a Git path or revision may be any name git accepts, whichever way it is set.
- **Installer and interface:** one host name check serves both, and a Proxmox VE address such as `https://-:::` is refused.
- **Templates:** the command line checks `--node`, `--storage`, `--bridge` and `--pool` as the interface does.
- **Backups:** a restore with a long name now shows its volumes, and a backup key that leaves no room for its metadata file name is refused.

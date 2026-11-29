### Added

- The setup check and `kubehenge appliance etcd-backups` warn, as Setup and Health do, that one Proxmox VE node's loss can lose every backup while no bucket target is set. The installer warns when the appliance's backup job goes to a node's own storage.

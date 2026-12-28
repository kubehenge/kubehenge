### Before you upgrade

- With an SDN VNet chosen for clusters, this release adds a Proxmox VE role, so the management cluster upgrades with an administrator's next session.

### Changed

- The controller may now read SDN VNets and zones (`SDN.Audit`), and refuses a cluster on a VNet that is saved but not applied, or a simple zone across several nodes.
- It also refuses a VLAN tag on a VNet that already tags its traffic, and a node MTU above the VNet zone's.

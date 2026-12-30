### Changed

- The controller may now read SDN VNets and zones (`SDN.Audit`), and refuses a VNet saved but not applied, or a new or moved cluster spanning nodes in a simple zone.
- It also refuses a VLAN tag on a VNet that already tags its traffic, and a node MTU above the VNet zone's.

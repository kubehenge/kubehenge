### Fixed

- **Network setups:** a link-local IPv6 gateway such as fe80::1 no longer makes a cluster's node addresses count as outside its network. A VNet saved in Proxmox VE but not applied is refused by name with "apply the SDN configuration in Proxmox VE first", and the installer offers only applied VNets whose zone reaches its node.

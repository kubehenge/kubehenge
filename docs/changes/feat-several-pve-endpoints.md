### Added

- **Proxmox VE failover:** the appliance, interface, CLI and controller move to another node's address when one gives no answer. The appliance finds the addresses at each apply.
- **Failover for the clusters:** with several nodes, a relay beside the cluster provider, cloud controller manager and CSI plugin moves their Proxmox VE calls to another node's address.

### Fixed

- **Management cluster:** a management node whose Proxmox VE node left the cluster is replaced by naming a live node in **Proxmox VE nodes**. Recreate and Recover take the node list too.

### Added

- **Management cluster:** one management node per apply moves, while running, from a host with several to one with none. The first node stays.

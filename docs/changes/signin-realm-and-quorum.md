### Fixed

- **Sign-in:** the realm chosen in the interface is used for a user name with an @ of its own, unless the name ends in a realm.
- **Proxmox VE:** a cluster without quorum shows "Proxmox VE has no quorum, changes wait" in the management cluster's health. Machines of offline nodes stay held and a stalled deletion names the quorum.

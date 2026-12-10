### Fixed

- **Sign-in:** the realm chosen in the interface is used for a user name with an @ of its own, unless the name ends in a realm.
- **Proxmox VE:** a cluster without quorum shows as "Proxmox VE has no quorum. Changes wait" on the management cluster's health. Machines of offline nodes stay held and a stalled machine deletion names the quorum, instead of lifting the hold at its ceiling and blaming capmox.

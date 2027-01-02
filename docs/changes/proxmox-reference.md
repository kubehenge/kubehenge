### Changed

- **Proxmox VE sign-in:** Cluster API now signs in through a relay beside it, and no machine is replaced. Each cluster gets a Secret `<cluster>.capmox` that holds no real token.

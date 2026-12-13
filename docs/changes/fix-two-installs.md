### Fixed

- **Setup:** the review says one Proxmox VE cluster holds one Kubehenge install, and the docs say so too.
- **HA release:** switching HA off releases only the install's own clusters, never those of a pool nested under it.
- **Uninstalling:** with several installs made by hand, the docs say to remove each by its module state.

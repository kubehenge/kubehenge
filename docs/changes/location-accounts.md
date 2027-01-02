### Added

- **Locations:** `kubehenge location add`, `change`, `remove`, `forget`, `list` and `check` look after further Proxmox VEs. An administrator's sign-in or token is used for that run and not kept.
- **Locations:** adding one makes the same users, roles and pools there as on the first, with the same rights, and keeps its own OpenTofu state.
- **Locations:** removing one is refused while it has clusters, and then leaves nothing of Kubehenge's behind. A stopped run is finished by running it again.
- **Locations:** forget gives up one that is gone for good, with its clusters, and lists what is left there.

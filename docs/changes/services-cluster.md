### Added

- **Services cluster:** one cluster can be marked at creation to carry a container registry for the others, set through its `servicesHost` variable.
- **Registry:** it serves your own images and caches public ones. Only pushing takes a password, which `kubehenge services credentials` shows.
- **Registry cache:** a cached public image nobody pulled for 30 days is removed by itself. Images you push under `local/` are always kept.
- **Kept address and CA:** a services cluster made again is reached and trusted as before. `kubehenge services forget` gives both up.
- **Services page:** Administration sets the services cluster up with a tick per service and shows each one's state, address, disk, clusters and last error. A cluster that was deleted can be made again or forgotten there.
- **Connecting clusters:** the page lists every cluster with a tick per service, what it takes in memory and why a tick is off. Nothing changes until **Apply**. `kubehenge cluster shared-registry`, `shared-metrics`, `shared-logs`, `shared-backups` and `shared-argocd` do the same for one cluster.

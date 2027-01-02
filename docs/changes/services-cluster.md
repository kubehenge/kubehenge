### Added

- **Services cluster:** one cluster can be marked at creation to carry a container registry for the others, set through its `servicesHost` variable.
- **Registry:** it serves your own images and caches public ones. Only pushing takes a password, which `kubehenge services credentials` shows.
- **Kept address and CA:** a services cluster made again is reached and trusted as before. `kubehenge services forget` gives both up.
- **Services page:** Administration sets the services cluster up and shows the registry's address, CA and push commands. A cluster that was deleted can be made again or forgotten there.

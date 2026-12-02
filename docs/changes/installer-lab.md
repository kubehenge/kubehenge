### Fixed

- **Installer:** the appliance keeps the MTU of its network. On a bridge with jumbo frames, or with an MTU given by `--mtu`, the container's own network tools had set the interface back to 1500, so large frames never passed.

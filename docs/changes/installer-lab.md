### Fixed

- **Installer:** the appliance keeps its network's MTU. On a bridge with jumbo frames, or with `--mtu`, the container's network tools had reset the interface to 1500, so large frames never passed.

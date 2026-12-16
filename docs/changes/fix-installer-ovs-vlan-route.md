### Fixed

- **Installer:** on an Open vSwitch node whose default route leaves by a tagged internal port such as `vlan20`, the container now goes on that bridge and VLAN instead of untagged.

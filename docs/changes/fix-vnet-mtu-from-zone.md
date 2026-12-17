### Fixed

- **Network:** an interface MTU above the one a VNet's SDN zone gives, 1450 for a VXLAN or EVPN zone unless the zone sets another, is now refused instead of passing as 1500.

### Fixed

- **SDN simple zones:** a simple-zone VNet is refused when VMs may run on more than one node, as nodes never reached each other. Use a VLAN, VXLAN or EVPN zone, or one node.

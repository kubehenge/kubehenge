### Fixed

- **SDN simple zones:** a VNet in a simple zone is refused for a cluster whose VMs may run on more than one Proxmox VE node, and in the management cluster setup for more than one node. A simple zone gives each node a separate bridge, so the nodes never reached each other. Use a VLAN, VXLAN or EVPN zone, or one node.

### Fixed

- Smaller checks for particular Proxmox VE setups. The disk-room warning counts only the nodes the templates clone on. Pod and service ranges keep clear of the control-plane endpoint, load-balancer and DNS addresses, and the picked ranges too. A template build refuses a storage that is not active, and a build VLAN on a VNet that tags already. Setup refuses a workload storage that does not exist or takes no disk images. QinQ VNets count as tagging their traffic.

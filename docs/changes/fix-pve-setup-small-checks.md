### Fixed

- **Setup:** a workload storage that does not exist or takes no disk images is refused.
- **Template builds:** a storage that is not active is refused, and so is a build VLAN on a VNet that tags already. QinQ VNets count as tagging.
- **Disk room:** the warning counts only the nodes the templates clone on.
- **Addresses:** pod and service ranges keep clear of the control-plane endpoint, the load-balancer and DNS addresses, and each other.

### Changed

- On k3s without a load balancer add-on, ports of `LoadBalancer` Services that the firewall kept closed open by themselves after the upgrade. No node is replaced ([firewall](clusters.md#what-the-firewall-accepts)).

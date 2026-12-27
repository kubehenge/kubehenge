### Changed

- On k3s without a load balancer, the firewall now opens the ports of `LoadBalancer` Services by itself, on running clusters too. No node is replaced ([firewall](clusters.md#what-the-firewall-accepts)).

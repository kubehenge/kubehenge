### Added

- A management cluster run that cannot reach a node now says why in its log. It tries each node's Talos port once and names the address with what it saw: refused, no route, or no answer. Where nothing answers ARP while Proxmox VE reports the VM running, it says the network between guests seems to block it, and to check the switch or firewall for isolation between VMs ([troubleshooting.md](troubleshooting.md#setting-up-the-management-cluster-fails)).

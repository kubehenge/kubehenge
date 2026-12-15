### Fixed

- **kubeadm, RKE2 and k3s nodes:** once a node has joined, its boot log copy runs every five minutes instead of 15 seconds. Nodes from an older template keep the old pace until it is refreshed.
- **kubeadm, RKE2 and k3s nodes:** the first boot log copy after every reboot is made at once, and the pace marker is written only after a copy.

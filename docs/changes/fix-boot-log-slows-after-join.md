### Fixed

- **kubeadm, RKE2 and k3s nodes:** once a node has joined, its boot log copy runs at most every five minutes instead of every 15 seconds. That spares each node about 5,700 runs a day of up to nine `journalctl` processes. Nodes built from a template made before this change keep the old pace until the template is refreshed.

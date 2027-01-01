### Before you upgrade

- **Dual-stack RKE2 and k3s:** the upgrade replaces the machines of existing dual-stack clusters.

### Added

- **Dual-stack:** IPv4 and IPv6 clusters are now supported on kubeadm, RKE2, k3s and Talos, and tested in CI.

### Fixed

- **Dual-stack RKE2 and k3s:** nodes got no IP address, so the network did not come up.
- **Cilium with IPv6:** on kubeadm, k3s and Talos, nodes got no IPv6 pod range, so pods did not start.
- **RKE2 with Calico and IPv6:** Calico takes each node's own IPv6 address, never the API address.

### Internal

- The nightly run takes the dual-stack test through every distribution and CNI in turn.

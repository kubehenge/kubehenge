### Fixed

- **Health:** A control-plane roll no longer warns that one Proxmox VE node runs every control-plane machine while the new machine stands beside the old one.
- **Health:** A node whose kubelet is restarting no longer shows its clock as off. The clock check now compares each lease with when the API server wrote it, not with the appliance's clock.
- **Health:** Cilium's own startup taint no longer shows as a taint the pool does not set.

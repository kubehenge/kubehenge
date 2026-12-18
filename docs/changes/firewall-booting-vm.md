### Fixed

- **Firewall:** a node no longer comes up without its network card when Kubehenge writes the VM firewall while the node boots. The firewall flag on the VM's network cards now waits until the VM has run for two minutes.

### Fixed

- **Proxmox VE HA:** a control-plane VM that is already someone else's HA resource is left alone, with a warning event naming it. A cluster with no usable HA node shows `HARulesPending`.

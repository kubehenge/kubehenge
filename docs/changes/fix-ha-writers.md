### Fixed

- **Proxmox VE HA:** a control-plane VM that is already an HA resource of someone else is left alone and kept out of the cluster's rules, with a warning event naming it. A cluster whose nodes HA does not know yet is looked at again after 30 seconds, and one with no usable node shows HARulesPending instead of an HA free to use every node.

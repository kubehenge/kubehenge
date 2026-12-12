### Fixed

- **Firewall off:** switching a cluster's firewall off now turns each VM's firewall off first, so a failed step never leaves a VM dropping all traffic.
- **Hand-made HA resource:** a control-plane VM that already has one no longer stops the cluster's HA rules. Kubehenge leaves it alone and says so in an event.
- **HA rules:** a rule edited by hand (disabled, or its strictness or affinity changed) is set back. One with another comment is left alone, with an event.
- **HA nodes:** chosen nodes that Proxmox VE HA does not know no longer delete the rule that keeps VMs on them. A failing placement no longer holds back a deleted machine's release.
- **Volume holders:** their tags are checked before creating them, and a holder without its tags or description gets them.

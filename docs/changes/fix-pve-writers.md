### Fixed

- **Firewall off:** switching a cluster's firewall off now turns each VM's firewall off first, so a failed step never leaves a VM dropping all traffic.
- **HA rules:** a rule edited by hand (disabled, or its strictness or affinity changed) is set back. One with another comment is left alone, with an event.
- **HA nodes:** a failing placement no longer holds back a deleted machine's release. With no usable node, the rule that keeps VMs apart is no longer refused.
- **Volume holders:** their tags are checked before creating them, and a holder without its tags or description gets them.
- **HA cleanup:** an error reading one machine no longer removes the HA resource of a healthy control-plane VM.
- **Forget a machine:** a request to forget a machine held by HA is now refused with the reason, like any other refused request.
- **Firewall and tags:** switching the firewall off no longer switches off one the administrator enabled. A holder VM keeps the tags an administrator added.

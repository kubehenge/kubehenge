### Fixed

- **Firewall off:** switching a cluster's firewall off now turns each VM's firewall off first, so a failed step never leaves a VM dropping all traffic.
- **HA rules:** a rule edited by hand (disabled, or its strictness or affinity changed) is set back. One with another comment is left alone, with an event.
- **HA nodes:** a failing placement no longer holds back a deleted machine's release. With no usable node, the rule that keeps VMs apart is no longer refused.
- **Volume copies:** a holder VM that lacks its tags or description now gets them.
- **HA cleanup:** an error reading one machine no longer removes the HA resource of a healthy control-plane VM.
- **Forget a machine:** a request to forget a machine held by HA is now refused with the reason.
- **Firewall and tags:** a VM firewall you switched on yourself is left on when the cluster's firewall is off. A holder VM keeps tags you added.

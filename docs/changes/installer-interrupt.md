### Fixed

- **Installer, dropped SSH session:** a dropped SSH session no longer leaves the container locked. The installer stops creating it and Proxmox VE undoes the work.
- **Installer, small terminals:** the final screen of an install that ended with warnings fits 80 by 24 and keeps the address and how to sign in on screen.
- **Installer, VLAN bridges:** a VLAN-aware bridge whose node address sits on a VLAN device such as vmbr1.20 shows that device's subnet in the list of networks.

### Fixed

- **Installer, dropped SSH session:** the installer runs Proxmox VE's commands in a process group of its own, so a hang-up reaches the installer alone and it stops container creation with the signal that lets Proxmox VE undo its work. Before, the hang-up killed the create outright and left the container locked.
- **Installer, small terminals:** the final screen of an install that ended with warnings fits 80 by 24 and keeps the address and how to sign in on screen.
- **Installer, VLAN bridges:** a VLAN-aware bridge whose node address sits on a VLAN device such as vmbr1.20 shows that device's subnet in the list of networks.

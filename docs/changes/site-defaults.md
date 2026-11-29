### Changed

- **Time servers:** setup fills them from the Proxmox VE host's chrony servers and pools, which the installer reads at install and upgrade. A host with only Debian's pools keeps Talos's default.
- **Template refresh:** it runs in the site time zone, which the setup takes from the Proxmox VE node, not UTC. The same holds for settings sent through the CLI or a file.

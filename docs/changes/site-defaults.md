### Changed

- Setup fills the time servers from the Proxmox VE host's chrony servers and pools, which the installer reads at install and upgrade. A host with only Debian's pools keeps Talos's default.
- The template refresh runs in the site time zone, which the setup takes from the Proxmox VE node, instead of UTC. The same holds for settings sent through the CLI or a file.

### Changed

- The setup fills the management cluster's time servers from the Proxmox VE host's chrony servers and pools, which the installer reads into `KUBEHENGE_TIME_SERVERS` (`kubehenge serve --time-server`). Settings that name none use them. A host with only Debian's public pools keeps Talos's default. An upgrade with the installer takes the host's time servers too, and keeps the line already there when the host names none.
- The template refresh runs in the site time zone, which the setup takes from the Proxmox VE node, instead of UTC. The same holds for settings sent through the CLI or a file.

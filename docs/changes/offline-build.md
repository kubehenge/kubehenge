### Changed

- **Template builds:** an AlmaLinux or Rocky Linux template is built by a VM with no network. The appliance downloads and checks everything first.
- **Build form:** a bridge, VLAN and address are asked for only when building a Talos template.
- **Weekly refresh:** it builds through the same path, and its job has room for the medium.

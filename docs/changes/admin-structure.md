### Changed

- **Administration** pages hold what acts on one object. Every old address still works.
- **Appliance** holds Kubehenge's release and upgrades, the interface's address and certificate, and the export of its state.
- **Management cluster** holds its health, settings, admin credentials (kubeconfig and talosconfig), state passphrase and removal.
- **Certificates** keeps the DNS-01 credential every cluster shares.
- **Management cluster, Edit** opens the settings on a view of its own, with each node address numbered.
- **Templates:** Build now and Unpin ask once. A build with an older kernel than the previous one says no cluster moves to it.
- **Templates schedule:** it links to where it is changed. An empty refresh time zone says it follows the site's, and the CPU type offers Proxmox VE's types.
- **Certificates:** each source's help sits by its label, and a change says the browser may ask again.
- **Notifications:** Escape cancels a credential's form.

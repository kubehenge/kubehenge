### Changed

- **Administration** pages hold what acts on one object. **Appliance** has Kubehenge's release and upgrades, the interface's address and certificate, and the export of its state. **Management cluster** has its health, settings, admin credentials (kubeconfig and talosconfig), state passphrase and removal. **Certificates** keeps the DNS-01 credential every cluster shares. Every address still works.
- **Management cluster, Edit** opens the settings on a view of its own, with each node address numbered.
- **Templates:** Build now and Unpin ask once. A build whose kernel is older than the previous one says no cluster moves to it. The schedule links to where it is changed, and the refresh time zone says it follows the site's when empty. The CPU type offers Proxmox VE's types.
- **Certificates:** the help beside each source sits next to its label, and a change says the browser may ask again.
- **Notifications:** Escape cancels a credential's form.

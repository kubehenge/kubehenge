### Fixed

- **Templates:** a kubeadm template of a patch release that a newer one of the same minor version and node OS replaces is deleted once nothing needs it.
- **Management cluster:** each Helm release keeps its last five revisions, not all of them.
- **Installer:** the install script keeps only the release it just cached, not every one it ever installed.
- **Add-ons:** each add-on's Helm release in a workload cluster keeps its last five revisions.

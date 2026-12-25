### Added

- **Search** finds a machine by name, address or VM ID, and a Proxmox VE node by name.
- The **More** menu of a cluster has **Clone…**, which starts a new cluster from it.

### Changed

- On **Health**, workload problems and their alerts have a group of their own with its count, and do not degrade the cluster.
- A new cluster starts on **Talos**, marked as recommended.
- Confirm names each **Edit** button, shows the node OS and load balancer, and asks once for a missing access key.
- A Proxmox VE node's clock reads **clock off**, and the slow etcd disk warning names how many nodes and how slow.
- A refused management token has the same title and severity on every page.

### Fixed

- A tip closes on Esc without closing the dialog under it, and no longer covers its buttons.
- A node timeout with no limit shows its default instead of an empty field.
- The add-on cards say which add-on installs cert-manager.
- Why **Upgrade** is off shows in the row of the cluster's buttons.

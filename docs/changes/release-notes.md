### Before you upgrade

- Applying the management cluster with this release replaces every cluster's machines once. By default that apply starts by itself after you upgrade Kubehenge.
- All clusters roll at once, one machine at a time in each control plane and worker pool. Each cluster needs [spare addresses](install.md#network-and-addresses).
- To choose when a cluster rolls, pause it before you upgrade Kubehenge (**More**, **Pause**). Its machines are replaced after you **Resume** it.
- With OpenTofu, remove `cluster_datastore_allocate` from your module variables.

### Added

- **Management cluster:** edit **Proxmox VE nodes** to replace a node lost with its Proxmox VE node, or to move one off a shared node. **Recreate** and **Recover** take the list too.
- **Interface:** the **Clusters** page shows each cluster's CPU and memory use and last backup. Summaries and the management cluster show CPU and memory too.

### Changed

- **Proxmox CSI plugin:** every cluster now runs v0.23.0, which needs no `Datastore.Allocate` on the cluster's storage.
- **Autoscaling:** Kubernetes 1.37 clusters now run cluster autoscaler 1.37.0 instead of 1.36.1.
- **Faults:** the cluster list, a cluster's header and **Health** count, order and word a cluster's faults the same way. Failing pods are listed apart under **Workloads**.
- **Nodes:** a Proxmox VE node that is up but silent reads "not answering" everywhere, and one that is down reads "offline".
- **Clusters page:** rows have the cluster's actions, "+N" shows the rest of its Proxmox VE nodes, and a cluster without backups says so.
- **Cluster page:** the Summary leads with ready machines, the last backup and certificates. It also shows a skipped older-kernel node image and a Proxmox VE node whose clock is off.
- **Upgrades:** a cluster shows one set of machine counts and one state per machine. The run page lists events in a table and shows each running step's time.
- **Activity:** finished runs are listed. **Runs** opens as a small menu.
- **Search:** it opens on the clusters that need attention and the ones you visited last.
- **Machines:** the table shows each VM ID instead of the role. **Scale** and **Add pool** show the free memory and node addresses left.
- **Create cluster:** **Confirm** shows warnings first and folds the defaults away. Node timeouts are under **Machines**.
- **First-run setup:** it explains warnings, unreachable nodes and who gets full rights in Headlamp.
- **Options:** on/off settings have a switch in their row, the others a dialog. The plan review lists changes and problems first, and names nodes and machine counts.
- **Plans and Activity:** they say what changes, such as "Adds 2 machines" or the old and new value.
- **Templates:** builds are grouped under plain names and states, and **Used by** lists every cluster with a machine from the build.
- **Backups:** the access key comes first, **Restore** and **Delete** are in each backup's menu, and a target is edited in place.
- **Administration:** the management cluster shows its versions and whether backups are off. Token, key and certificate fields are clearer.
- **Management cluster apply:** it names a node that keeps refusing a host's certificate while it still runs, not only after it fails.
- **Template builds:** each ISO upload carries its SHA-256, so Proxmox VE checks the file. A missing import storage error now says what to do.
- **Account:** the account controls are in a menu behind your user name.
- **Add-ons:** clusters get Headlamp 0.47.0, kube-vip v1.3.3, Grafana 13.4.1 and Proxmox cloud controller manager v0.16.2, with newer Argo CD, Loki, monitoring, Traefik and CSI plugin charts.
- **Appliance:** it runs OpenTofu 1.13.13 and Headlamp 0.47.0.

### Fixed

- **Deploy keys:** **Rotate deploy key** works again. A removed cluster's backup keys can be deleted, and a cluster spec restores its secrets.
- **Machine creation:** a machine's cloud-init ISO now goes to the **Cloud-init images** storage, which ends random 403 errors.
- **Warnings:** the interface and the CLI show the warnings that `kubectl` shows when you create or change a cluster.
- **Unreadable clusters:** actions are off while a cluster's state cannot be read, and a disabled action says why.
- **Suggested fixes:** they name the node and VM they are about.
- **Health:** an upgrade is reported once, and run events read in plain words, with the controller's own message behind **Details**.
- **Clone:** cloning a cluster copies its settings and names what it cannot copy.
- **Create cluster:** a cluster can be created while backups or snapshots wait for a key.
- **Options:** Cluster Mesh asks for a peer, and **Undo** for Logs is off while a planned change switches Monitoring off.
- **etcd snapshots:** a requested snapshot shows its state, the schedule has an **Edit** button, and switched-off backups stand out.
- **Upgrade search:** **Upgrade** is no longer offered for a cluster with nothing newer.
- **Backup targets:** a target that a cluster uses can no longer be deleted.
- **Management settings:** errors name their Proxmox VE node, and fixed settings show as plain text.
- **Time zones:** node refresh and add-on change times name their zone when your browser is in another one.
- **Certificate notice:** it points to **Administration, Certificates**.
- **Many clusters:** one that does not answer no longer holds up checks of the others, and Kubehenge calls the Proxmox VE API far less.
- **Recover on k3s:** it now removes replaced control planes from etcd, so the API stays up. A **Recover** cut off by a controller restart now finishes.
- **Talos clusters:** replacing the control plane that holds the shared API address no longer takes the API away for a minute.
- **Deleting machines:** a control-plane VM that cannot join HA no longer blocks deleting another. A delete stuck on HA for 20 minutes says why.
- **HA:** an edited rule is set back, one with your own comment is left alone, and a read error no longer takes a healthy control-plane VM out of HA.
- **HA placement:** a failed placement no longer holds back a deleted machine. Forgetting a machine that HA holds is refused with the reason.
- **Firewall:** switching it off cannot leave a VM dropping all traffic, and a firewall you switch on yourself stays on.
- **New VMs:** a VM's firewall is written even when Proxmox VE lists the VM late.
- **Volume snapshots:** the VMs that hold the copies keep tags you add, and get missing tags or notes back.
- **Lost hosts and etcd:** one unresponsive guest agent or slow etcd member no longer delays the checks of the others.
- **Template builds:** short network drops no longer end a build, and a restart or failed clean-up no longer loses or repeats a build request.
- **Template clean-up:** leftover build VMs go with their cloud-init image, and replaced kubeadm patch templates are deleted once unused.
- **Node image refresh:** building from package repositories needs under half the memory, so it no longer starves a small management node.
- **Disk use:** Helm releases keep five revisions, and the install script keeps only the release it just cached.
- **Removal:** **Administration** no longer shows a removed management cluster as ready for a moment.

# Changelog

Versions follow [Semantic Versioning](https://semver.org/). Before 1.0.0 a minor version may change behaviour. Each release says first what to do before upgrading, then gives its highlights and its changes by kind. Changes not yet released show under `[Unreleased]` on the website.

## [Unreleased]

## [0.8.2] - 2027-01-02

### Before you upgrade

- From 0.8.0 or 0.8.1 with the management cluster upgrade to 0.8.0 done, no machine is replaced. From 0.7.2 or older, or with that upgrade still to run, read 0.8.0's **Before you upgrade** first.

### Highlights

- **RKE2 on AlmaLinux and Rocky Linux** starts again after a node reboots. Kubehenge repairs running nodes by itself where etcd restores are on, the appliance's default.
- **Automatic upgrades** of Kubehenge and of the management cluster no longer get in each other's way.
- **Backups:** when Velero refuses a backup before it starts, the page now says why.
- **Proxmox VE errors:** with several Proxmox VE nodes, an error such as a proxy's 503 is no longer taken for success, which could leave a VM behind.

### Fixed

- **RKE2 after a reboot:** on AlmaLinux and Rocky Linux nodes, RKE2 did not start again. Nodes from new template builds start it ([node image refresh](clusters.md#node-image-refresh)).
- **Running RKE2 clusters:** with [etcd restores](install-settings.md#etcd-restores) on, the appliance's default, each node is repaired in place. A node already down comes back if its VM runs.
- **RKE2 without etcd restores:** until new machines replace the old ones, run `systemctl daemon-reload` and `systemctl start rke2-server` on a rebooted node. On a worker, start `rke2-agent`.
- **Blocked buttons:** only one tip shows at a time. Hovering another blocked button hides the focused one's tip until the pointer leaves.
- **Review plan:** upgrade windows name the site's time zone, not UTC, when they name none of their own.
- **Automatic upgrades:** the management cluster's upgrade now waits while Kubehenge upgrades itself. Before, Kubehenge's own upgrade could be lost for that night.
- **Notifications:** after a restart with a slow release index, a waiting release is no longer reported as resolved and then announced again.
- **Upgrades:** while the first check for releases is still running, the page shows **Checking** instead of **Check failed**.
- **AI assistants:** the list of etcd snapshots now says why a snapshot was not taken. Before, the request vanished without a reason.
- **Start from:** picking a cluster while the page was still loading could give the new cluster schedules in UTC, not the site's time zone.
- **Backups:** a backup that Velero refuses before it starts now shows why, on the page, in the API and to AI assistants.
- **Proxmox VE errors:** with several Proxmox VE nodes, Cluster API could take an error such as a proxy's 503 for success, and leave a VM behind. It now sees a failure and tries again.
- **Log outputs:** a Loki output that is down or overloaded no longer delays the cluster's own logs by up to ten minutes. Once its queue is full, that output loses lines.
- **Monitoring:** Grafana has ten minutes for its first start. On a slow or busy node it could be restarted before it was up, over and over.
- **Grafana sidecars:** each now has its own health port, so neither logs that port 8080 is taken.

## [0.8.1] - 2026-12-31

### Before you upgrade

- From 0.8.0 with its management cluster upgrade done, no machine is replaced. From 0.7.2 or older, or with that upgrade still to run, read 0.8.0's **Before you upgrade** first.

### Highlights

- **Automatic upgrades** no longer lock everybody out while they check for a release or download it.
- **Moving a management node** no longer fails when a backup has just run.
- **Health** says which alerts are firing, and which user lacks a privilege.

### Fixed

- **Automatic upgrades:** nobody is locked out during the check or the download. A release that was rolled back is no longer installed again every day.
- **Release index:** an index that does not answer no longer makes the whole interface hang.
- **Upgrade hour:** until upgrade settings are saved, the hour is in the site time zone, no longer always UTC. A clock that was once ahead no longer stops automatic upgrades.
- **Moving a management node:** an apply during or just after a backup waits up to five minutes for the backup's disk to detach, instead of failing at once.
- **Health:** the Alerts tile names the first firing alerts. When a cluster's token lacks a privilege, the message names the user to grant it to.
- **Schedules:** a last backup or snapshot time outside your browser's zone names its zone. When the site's zone cannot be read, the page says so instead of claiming UTC.
- **Notifications:** an old failed run is no longer sent again and again.
- **Cluster Mesh:** two linked clusters made at once no longer show one of them with an error for a moment.
- **Command line:** `kubehenge appliance upgrade <version>` no longer ends with the result of an earlier upgrade to another release.
- **Blocked actions:** **Escape** closes the tip that says why.

## [0.8.0] - 2026-12-31

### Before you upgrade

- The management cluster upgrade replaces control planes of clusters without CIS or `restricted`. It starts on **Upgrade…**, or when someone with [setup privileges](install.md#who-may-set-it-up) signs in, if no passphrase is needed.
- If Setup has a proxy with a password, clusters without a proxy of their own now use it, which replaces all their machines.
- Replacing goes one machine at a time and needs [spare addresses](install.md#network-and-addresses). To choose when, pause a cluster before you upgrade Kubehenge (**More**, **Pause**).
- A cluster with no Pod Security level set now allows every pod, where `baseline` refused privileged and host-access pods. CIS clusters stay `restricted`.
- To keep `baseline`, set it with `kubectl` before you upgrade Kubehenge. A cluster that has a `podSecurity` variable, as with Kyverno, takes `admission: baseline` inside it (`kubectl edit`).
- Without that variable: `kubectl -n <ns> patch cluster <name> --type=json -p '[{"op":"add","path":"/spec/topology/variables/-","value":{"name":"podSecurity","value":{"admission":"baseline"}}}]'`.
- **Key for etcd snapshots** (**Administration**, **Backups**) is gone: enter it per target with **Edit**, or clusters without their own get no snapshots. Then delete Secret `clusters/kubehenge-backup`.
- Everyone is signed out this once. A rollback asks for a new sign-in too.
- etcd restores, Headlamp sign-in for kubeconfig admins and Headlamp's actions and app catalogue switch on, even where you had switched them off. Switch off what you do not want.
- Patch releases that rebuild no machine now install by themselves (03:00 UTC by default) unless you chose otherwise. If you chose minor releases, 0.8.0 installs, then you get all patches, rebuilds too.
- `kubehenge-upgrader@pve`, the automatic upgrades' user, gets `Sys.Modify` on `/`, which also [changes datacenter settings](upgrading.md#what-the-appliance-keeps). The controller may read cluster VNets (`SDN.Audit`).
- From 0.7.1 or older, also read **Before you upgrade** of each release you skip.

### Highlights

- **AI assistants** can help run your clusters, never with more rights than yours, and you decide on their changes.
- **A lost Secret** no longer means a lost cluster spec: put it back from the stored copy.
- **Fewer chores:** later upgrades leave you signed in, and an appliance left off for a month reconnects by itself.
- **Less to prepare:** no Git host keys to paste, and new RKE2 and k3s patches are usable without a new Kubehenge.
- **`kubehenge` on your computer:** downloads for Linux, Windows and macOS.

### Added

- **AI assistants:** connect one over MCP (Model Context Protocol, how assistants use tools) from one prompt or with an API key. See [AI assistants](assistants.md).
- An assistant searches logs and settings with secrets left out, creates clusters from exported specs and sets up backups. It asks what is undecided, and you enter keys on its card, not in chat.
- You approve an assistant's changes in the interface or with `kubehenge approve`, can stop or remove it at once, and can keep a cluster [read only](assistants.md#keep-one-cluster-read-only).
- **Lost Secrets:** **Restore Secrets…** or `kubehenge cluster restore-secrets` puts [lost or damaged ones back](clusters.md#putting-back-a-lost-secret). A lost backup key, etcd key or CA reads as Degraded.
- **Command line:** the downloads come with checksums, an SBOM (a list of what is inside) and attestations of how they were built.
- **etcd snapshots:** download the key that opens them, or run `kubehenge appliance etcd-backups key`. Download it again after you change the target.
- **Backup keys:** `backups.sharedCredential` gives a cluster its target's key through kubectl or GitOps, and `kubehenge appliance target-key` stores that key from the command line.
- **Backup targets:** a store without SSE-C (encryption with a key the client sends) or with http only can be [allowed](install-settings.md#backup-targets). Off by default and strongly advised against.
- **Mail:** **Allow unencrypted** sends notifications to a server without STARTTLS. Off by default and strongly discouraged.
- **Search** finds a machine by name, address or VM ID, and a Proxmox VE node by name.

### Changed

- **Pod Security** and **CIS hardening** are chosen per cluster, and CIS can now be switched off, rebuilding every machine. A script sending `cis: false` needs the cluster's name in `confirm`.
- **Sign-in:** a browser sign-in ends after 8 hours unused or 30 days in all ([settings](install.md#sign-in)). Repeated failures wait at most a minute, not 15.
- **API tokens:** a new one now has your own rights unless you tick **Own rights** (`--same-privileges=false`), which starts it with none. It shows its expiry date.
- **GitOps:** an SSH repository's host keys are read on first use if you give none. A changed key is reported: accept it with **Trust new key** or `kubehenge cluster gitops trust-host-key`.
- **Argo CD** without an identity provider signs in its local `admin` with a [generated password](clusters.md#argo-cd-and-flux-interfaces).
- **k3s firewall:** without a load balancer add-on, the ports of `LoadBalancer` Services are now open.
- **RKE2 and k3s:** a new patch release is checked and pinned on first use, and stays in use after an upgrade ([how](upgrading.md#releases-kubehenge-does-not-pin)).
- **Cluster specs:** `kubehenge cluster create --from` names each Secret it cannot open and asks whether to go on, and `--without-secrets` is deprecated.
- **Management cluster:** an upgrade changing Proxmox VE roles now starts at a sign-in with setup privileges. A restored appliance gets automatic upgrades back then, unless a passphrase is needed.
- **Lost management VMs:** an apply that finds fewer than half of them gone makes them again before any version changes, automatic upgrades included.
- **etcd restores:** they need `VM.GuestAgent.Unrestricted` on `/`. An apply by someone without it still works and leaves them off until someone who holds it applies.
- **SDN:** a VNet saved but not applied, a cluster spanning nodes in a simple zone, a VLAN tag on a tagged VNet and a node MTU above its zone's are now refused.
- **Releases:** the appliance upgrades from a release index older than 14 days, with a warning. `install.sh --release` needs no `--sha256` with its `SHA256SUMS` file beside it.
- **Export** offers a generated passphrase, and `kubehenge appliance export` prints one when given none.
- **Versions:** the management cluster and new Talos templates move to Talos 1.14.9, and the k3s Cluster API provider to 0.6.0.
- **New clusters** start on Talos. The **Confirm** step shows the node OS and load balancer, and asks once for a missing access key.
- **Upgrades:** the review shows the last backup, health problems and pods that stricter Pod Security would refuse. A draining machine names what holds it and when it times out.
- **Health:** workload problems have a group of their own and no longer degrade the cluster.
- **Restores:** you tick namespaces from those the cluster has now and see the item count. The command palette opens the restore of the newest backup.
- **Activity:** long values are behind **Show**, with secrets masked. Only those who may read a cluster's settings see its values.

### Fixed

- **Proxy:** one that needs a password now reaches the clusters' nodes and add-ons, and Setup says how many clusters replace their nodes before it saves.
- **Appliance:** Debian security updates use the proxy saved in Setup. Where they never installed, saving a proxy installs them.
- **Reconnecting:** an appliance off for over 30 days reaches its management cluster again by itself. With a required passphrase, press **Reconnect…**.
- **Browser:** after one visit with a valid certificate, a later certificate error no longer locks you out. Headlamp takes changes behind a reverse proxy that rewrites `Host`.
- **Sign-in:** a cancelled sign-in or a second factor it cannot take is explained, and a Proxmox VE outage no longer counts as a failed attempt.
- **Cluster specs:** they keep log output credentials and every labelled Secret, and a Secret lost by accident stays in the stored spec.
- **etcd snapshots:** one asked for right after an etcd restore or a control-plane restart now waits for etcd instead of failing.
- **Failures now shown:** a Proxmox VE HA change that fails, and a cluster spec that cannot be stored in the backup target.
- **Templates:** kubeadm templates build where Sigstore is unreachable, the new cluster form offers a release once built, and `kubehenge template list` names what it leaves out.
- **Proxmox VE:** boot logs and the duplicate address check work with `qemu-server` older than 9.1.5. A VM that holds snapshot copies is found when its node is down, not made twice.
- **Installing:** the installer shows why a container ID or `--proxmox-ca` file is refused.
- **Reinstalling:** the installer no longer reports the address of an appliance deleted moments ago as in use.
- **Upgrading by hand:** Administration no longer reports `install.sh --upgrade` as cut off when an automatic upgrade falls due while it runs.
- **Upgrades:** automatic Kubernetes upgrades no longer wait forever on a Calico cluster whose Calico webhook has both copies on one node, as with one worker.
- **Setup:** a cancelled or cut-off setup no longer stops the next one with roles or names that already exist. A cancel now waits while Proxmox VE users and roles are made.
- **Alerts:** a firing one says in plain words what is wrong. The overcommit alerts no longer stay on for good where only one node takes ordinary pods.
- **Interface:** **Ready for reboot** names every cluster a node would stop, a missing privilege says what to grant, backup times use the site's zone and more pages fit a phone.

### Security

- **Cluster specs:** in specs stored from now on, opening Secrets under a new cluster name takes an offline key, an administrator or `VM.Allocate` on the original cluster's pool.
- **Logs and reports:** more kinds of secrets are left out, such as private keys split over lines.

## [0.7.2] - 2026-12-29

### Before you upgrade

- From 0.7.0 or older, read 0.7.1's **Before you upgrade** first: that change replaces every machine once. From 0.7.1, no machine is replaced.

### Highlights

- **Backups:** you can restore a backup from the interface again. 0.7.0 and 0.7.1 refused every restore.
- **etcd snapshots:** downloads are no longer cut short. Download again any snapshot you saved with an earlier release.
- **Cluster specs:** a cluster made again from its spec keeps every worker pool. It can also go into a new namespace with its Secrets.
- **Upgrades:** automatic Kubernetes upgrades now start on clusters with slow etcd disks.
- **Logs:** the controller and the web interface write their errors to their logs again.

### Fixed

- **Backups:** a backup can be restored from the interface again. Before, every restore was refused before it began.
- **Backups:** a cluster with more than 500 backups shows the newest ones again. A new backup is now refused while any other still runs.
- **Backups:** saved cluster specs now reach the backup target, where none had been stored since 0.5.0. Specs and etcd snapshots also upload to buckets with a default object lock retention.
- **etcd snapshots:** downloads are no longer cut short and reported as done. Download again any snapshot you saved with an earlier release.
- **etcd snapshots:** a long download from the backup volume is no longer cut off when the volume goes back to sleep.
- **Cluster specs:** a cluster made again from its spec keeps every worker pool and the control plane's own settings. Before, only the first pool came back, without most of its settings.
- **Cluster specs:** a spec can now make a cluster in a new namespace, with its Secrets. A missing ConfigMap is refused with advice to apply it with `kubectl` first.
- **Upgrades:** automatic Kubernetes upgrades could fail to start on a cluster with slow etcd disks, as its disk warning changed at the same moment. They start now.
- **Upgrades:** an automatic management upgrade that must make a node VM, such as one deleted by hand, now stops first and names it. **Upgrade…** on the Administration page creates it.
- **Logs:** the controller and the web interface write their errors to their logs again, which they have not since 0.6.0.
- **Logs:** a node or API that does not answer for a while is no longer logged as an error. A refused token, permission or certificate still is.
- **Installing:** the management cluster's set-up no longer fails while its providers still become ready one by one. It gives up after ten minutes without progress, or half an hour.
- **Installing:** on a slow or busy host, the controller now gets five minutes to start, and the Cluster API operator is no longer restarted when its node is busy.
- **Installing:** when no storage takes containers or templates, the installer says where in Proxmox VE to allow them.
- **Templates:** where `local` cannot take the downloaded image, `template create` and `refresh` pick the only storage that can. With several, they ask for `--import-storage`.
- **Clusters:** specs and settings over 64 KiB, such as with a company CA bundle, are no longer refused. The interface takes up to 1.5 MiB.
- **Clusters:** certificate domains or host names with accented or non-Latin letters, and GitOps Secret names Kubehenge now keeps, no longer block changes and upgrades.
- **Clusters:** a delete-etcd-snapshots annotation set to anything but "true" no longer blocks later changes. The snapshots are kept.
- **Clusters:** a new cluster saved while Proxmox VE did not answer is now checked before it is created. A change saved then warns that it was not fully checked.
- **Deleting:** deleting a paused cluster in the interface or with `kubehenge cluster delete` now resumes it, so it finishes. After `kubectl`, the cluster says how to resume it.
- **Volumes:** a released volume on shared storage is deleted again, where it was left behind.
- **Virtual machines:** the list of VMs that no cluster owns is updated again. A VM deleted while Kubehenge reads the list no longer fails the step.
- **Machines:** you can silence or unsilence a single machine and forget a stuck one again, from the interface and `kubehenge`.
- **Health:** a stopped autoscaler now raises its warning. A Talos control plane in a namespace the interface does not manage shows instead of a permission error.
- **Activity:** a cluster's **Activity** view lists who stored or removed one of its credentials.

### Security

- **Secrets:** a failed fetch of Rancher's agent manifest or of a Velero file no longer puts its token or signed link into logs or status.

## [0.7.1] - 2026-12-28

### Before you upgrade

- Applying the management cluster with this release replaces every cluster's machines once. By default that apply starts by itself after you upgrade Kubehenge.
- All clusters roll at once, one machine at a time in each control plane and worker pool. Each cluster needs [spare addresses](install.md#network-and-addresses).
- To choose when a cluster rolls, pause it before you upgrade Kubehenge (**More**, **Pause**). Its machines are replaced after you **Resume** it.
- With OpenTofu, remove `cluster_datastore_allocate` from your module variables.

### Highlights

- **Web page:** rotating a Git deploy key, deleting a removed cluster's backup keys and restoring saved secrets work again, after being refused since 0.7.0.
- **Upgrading from 0.7.0:** your appliance and its clusters can still be changed afterwards. Every machine is replaced once, so read **Before you upgrade** first.
- **New machines:** random 403 errors no longer stop Proxmox VE from creating them.
- **A lost Proxmox VE node:** you can now replace the management cluster node that was on it.
- **At a glance:** the list of clusters shows how busy each one is and when it was last backed up.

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

- **API tokens:** making an API token in the interface or with the CLI no longer fails with `privsep type check ('boolean') failed`.
- **Deploy keys:** the web page no longer refuses **Rotate deploy key**, deleting a removed cluster's backup keys, or restoring the secrets with a cluster spec.
- **Machine creation:** a machine's cloud-init ISO now goes to the **Cloud-init images** storage, which ends random 403 errors.
- **Warnings:** the interface and the CLI show the warnings that `kubectl` shows when you create or change a cluster.
- **Unreadable clusters:** actions are off while a cluster's state cannot be read, and a disabled action says why.
- **Suggested fixes:** they name the node and VM they are about.
- **Health:** an upgrade is reported once, and run events read in plain words, with the controller's own message behind **Details**.
- **Clone:** cloning a cluster copies its settings and names what it cannot copy.
- **Create cluster:** a cluster can be created while backups or snapshots wait for a key.
- **Options:** Cluster Mesh asks for a peer, and **Undo** for Logs is off while a planned change switches Monitoring off.
- **etcd snapshots:** a requested snapshot shows its state, the schedule has an **Edit** button, and switched-off backups stand out.
- **Search:** **Upgrade** is no longer offered for a cluster with nothing newer.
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

## [0.7.0] - 2026-12-25

### Before you upgrade

- A cluster whose certificates come from its own CA gets a new CA and new certificates. Download the CA (**More**, **CA certificate**) and trust it wherever the old one was trusted.
- Replace every extra recipient of the stored specs (`age1...`) with a post-quantum key (`age1pq1...`, made by `age-keygen -pq`) in the backup settings. Specs that hold Secrets are not stored until then.
- Export the appliance again after replacing an extra recipient, which also replaces an older recovery key.

### Highlights

- **Proxmox VE failover:** the appliance, interface, CLI, controller and each cluster's providers move to another node when one stops answering.
- **Silence:** maintenance silences for health items and alerts, from the interface, CLI or an annotation.
- **Post-quantum backups:** a new install encrypts snapshots and specs to age post-quantum keys.
- **Talos templates:** build with no network.
- **Rebuilt Administration pages:** one width, edits in place, Fix buttons named by what they fix.

### Added

- **Interface:** a cluster's page links to the web interfaces of its add-ons that have a host name: Headlamp, Grafana, Rancher, Argo CD and Flux. `kubehenge cluster get` lists them under `webInterfaces`.
- **Setup:** the egress proxy choice says that add-ons do not trust the proxy's CA.
- **kubectl:** warns when a cluster behind a proxy reads its GitOps repository over SSH, as SSH does not go through the proxy.
- **Setup and `kubehenge appliance settings`:** warn when the proxy has credentials, which clusters do not get, or when a mirror host that looks internal is not in the proxy exceptions.
- **kubectl:** warns when a cluster's own mirror host that looks internal would go through the proxy.
- **Setup:** the check before the apply warns of each outside host the appliance cannot reach, naming the setting that would cover it. A saved mirror covers its host.
- **CLI:** `cluster credential list`, `set` and `delete` manage a cluster's typed credentials as the interface does. Values come from a file or standard input, never from a flag.
- **Automatic upgrades:** **New token** and `appliance management-upgrades --new-token` replace the API token in place. The old one is deleted only once the new one signs in.
- **Automatic upgrades:** a new token is refused while an apply or upgrade runs, with the reason shown on the disabled button.
- **GitOps:** **New key** and `cluster gitops rotate-key NAME` replace a cluster's deploy key. They show the new public key, and the old key stays in use until the repository takes the new one.
- **Setup check:** warns when the management VMs' storage is LVM, LVM-thin or ZFS on hard disks alone. etcd needs SSD or NVMe there.
- **Proxmox VE failover:** the appliance, interface, CLI and controller move to another node's address when one gives no answer. The appliance finds the addresses at each apply.
- **Failover for the clusters:** with several nodes, a relay beside the cluster provider, cloud controller manager and CSI plugin moves their Proxmox VE calls to another node's address.
- **Machines of a change:** each machine step of a run's page lists its machines with node, state, reason and age, with their events, and its info mark says in what order they are replaced.
- **Troubleshooting:** the page says how to revoke a leaked module token, by deleting it in Proxmox VE and applying the management cluster again.
- **Troubleshooting:** the page says what to do when a cluster's admin kubeconfig, or the management cluster's talosconfig or kubeconfig, leaks, with the CA rotation steps for each distribution.
- **CLI:** `kubehenge cluster health NAME` prints a cluster's standing as the Health page ranks it, what needs attention and its failed runs. It exits 2 unless the cluster is healthy.
- **Support bundle:** it holds the Kubehenge and Proxmox VE versions and every Cluster API provider's log.
- **Support bundle:** the management bundle also holds the newest 32 MiB of the upgrade journal and status.
- **Support bundle:** the bundle text says a log can still hold a secret, so read it before sharing.
- **Interface:** Report a problem is also offered on the Health view of a degraded or stuck cluster.
- **Recovery key:** `kubehenge appliance spec-key rotate` and a **Replace key** button replace the key for stored specs' Secrets and re-seal every spec.
- **Recovery key:** an export taken during a rotation carries both keys, so the next run finishes it.
- **Recovery key:** a spec stored while the key is replaced is sealed to the new key. A spec no known key opens is skipped and listed.
- **Recovery key:** the old key is kept while it holds Secrets only that key opens.
- **Recovery key:** an export older than the last key replacement still imports, and says how many stored specs cannot be opened. A newer export is needed.
- **Silence:** keep a cluster's or node's health items and alerts from counting during maintenance, from the interface, `kubehenge silence` or an annotation ([clusters.md](clusters.md#silence)).

### Changed

- **Management cluster:** its upgrade starts at once after an appliance upgrade, and no longer waits for the upgrade hour.
- **Management cluster:** the upgrade starts with the first signed-in administrator who holds every right it needs, such as the one for Proxmox VE HA, or with the automatic upgrader.
- **Certificates:** the docs now say that `dns-01` reaches the DNS provider directly, not through the Setup proxy or the Site CA.
- **Setup:** the proxy exceptions hint names the management nodes' network, and the docs say cluster networks must be listed.
- **Docs:** they now say that the release mirror, the Talos image factory, the cert-manager chart and template build sources need GitHub or the proxy.
- **Docs:** an upgrade without GitHub or the proxy uses the shell.
- **Docs:** the k3s CLI examples carry the `+k3s1` suffix and the sample installer output matches the real one.
- **Docs:** the template CLI route says where it runs and how it signs in. The list of what stays after an add-on is switched off covers every add-on.
- **Backups:** new keys for snapshots and specs are age post-quantum keys, and extra recipients must use one (`age1pq1...`). Keys made by an earlier release keep working.
- **Cluster API:** clusters and the management cluster now run Cluster API v1.15.
- **Installer:** it refuses a Proxmox VE node that is not amd64 at once, with a message.
- **Talos upgrades:** the `TalosDrainBlocked` warning appears only once pods have refused to leave a node for 5 minutes. A brief eviction hold no longer warns.
- **Events:** a node's start-up and removal warnings that have stopped fold into one line per node. During a change, so do the warnings of pods it moved, in one line that reads settling.
- **Events:** the metrics server of RKE2, k3s, kubeadm and Talos is recognised. Cluster API's node link, volume detach and template replacement read in short words.
- **A run before its machines:** a change shows a "Start rollout" step between Accepted and the machine steps. It names what the cluster waits for until its topology carries the change.
- **A run's events:** they stand in the order they were first seen. A repeat updates its own line instead of jumping to the end.
- **Passphrase:** setting or removing the state passphrase now says that the old key still opens older exports and backups. The export warning shows after each change.
- **Administration layout:** every tab keeps forms and facts at one centred width with the action beside the value. Only tables use the full width.
- **Administration layout:** a form's boxes keep one readable length on every screen. Cards run to one edge, so every action column ends together.
- **Administration layout:** on wide screens the Setup and Create cluster pages keep one wide width.
- **Management settings:** Edit settings is its own page, `/administration/management/edit`, with a section list and Apply always in view.
- **Management settings:** a node that does not answer is named under that node, with only the cure. The Apply reason is short.
- **Management settings:** the Pod and Service ranges no longer hang below the form, and its section headings sit above their groups.
- **Management settings:** the form drops its "fixed after creation" hints and names its advanced groups.
- **Management health:** the first fault has a primary Fix button. Fix buttons are named by what they fix, such as Fix pve3 or Fix etcd.
- **Management health:** a reboot blocker shows once instead of on every node, and so does a node that does not answer.
- **Templates:** builds are grouped by distribution and node OS, with their state, the clusters using them and one action per row.
- **Templates:** the page opens with Build template, and a blocked Roll out or Unpin shows its reason beside the button.
- **Notifications:** the page names the events it notifies on in one sentence. The schedule form shows Save only once something changed.
- **Notifications:** targets are listed once set and added from one Add target list with a type select.
- **Activity:** empty lists say so in one line, and the period joins the other filters.
- **Administration tabs:** the Management tab shows the cluster's state, and the Appliance tab is hidden off an appliance. The side rail is compact on these pages.
- **Backups:** one state line gives the schedule, the last snapshot and the next run.
- **Backups:** backup targets are edited on this tab and identity providers on Management, each with its own Apply.
- **Backups:** a list of backup targets or identity providers shows Apply only once it has changed, and adding a target says what is missing.
- **Backups:** a backup target reads "name: bucket at host" and its button says Delete. The two S3 keys are named apart.
- **Backups:** a stored key shows Replace instead of empty fields.
- **Settings:** options that switch something on are switches. A disabled Save names the first problem or field to fill in.
- **Settings:** buttons that open a form no longer end in dots.
- **Certificates:** the page leads with Valid until and a one-line CA status. The fingerprint and chain are folded away.
- **Certificates:** the public address and DNS-01 credential are edited in place, and Save shows only once the address differs.
- **Certificates:** the new source is one select, with its description behind an info mark.
- **Templates:** the build schedule is edited in place, Build now is one action, and a release is pinned from one Pin release field.
- **Templates:** a pinned release's digests are checked first and shown once pinned. Deleting a template needs its VM ID typed.
- **Dialogs:** setting the state passphrase and deleting a credential now happen on the page, without a dialog.
- **API tokens:** an Administration tab for administrators. Other users keep the link in the account menu.
- **API tokens:** an empty list sits beside Create token.
- The version stays in the top bar from 1300 px wide.
- The set-up dialog's fields carry their units in the label.
- **Demo:** a refused download of the admin credentials shows one note instead of an error.
- Collapsible sections such as All settings and Fingerprint and chain show a marker.
- Apply again has an info mark that says what it does, and names the Proxmox VE node that is not reachable, as the edit form does.
- Fact labels sit on the baseline of their values, and the Templates hardware row has even room.
- A form that opens in place scrolls into view.
- **Templates build with no network:** a Talos template's imager, installer base and guest agent are downloaded by digest and checked before the build. The build VM has no network device.

### Fixed

- **k3s and RKE2:** upgrading to v1.35.11, v1.36.7 or v1.37.3 no longer fails on the bundled Gateway API CRD and runtime class charts with "forceConflicts enabled when serverSideApply disabled".
- **Kubeadm templates:** a dropped connection or a busy registry no longer fails a template bake, because image pulls and signature downloads are tried five times. A bad signature still fails at once.
- **Recovering the management cluster:** after losing every node, the recovery restores the appliance's own copy at once. It no longer waits ten minutes for the backup volume's store, which needs etcd.
- **Install:** creating a cluster right after install no longer fails for minutes with "x509: certificate signed by unknown authority" from the cluster webhook.
- **Add-ons:** switching an add-on on while its removal still runs now waits for the removal instead of rewriting the proxy.
- **Add-ons:** a fixed chart from a new release is no longer held behind a closed upgrade window while the add-on's release is not Ready.
- **Health:** a removal or install that does not finish, and cluster resources that do not apply, show as warnings after a while.
- **Health:** failed and stuck add-on rows name `kubectl describe helmreleaseproxy`, and silent removal waits log what they wait for.
- **Notifications:** the management cluster's admin credentials and an installer-made interface certificate send a weekly warning in their last 30 days, until an apply renews them.
- **Notifications:** the credentials error once expired. `kubehenge appliance status` shows the expiry date.
- **Autoscaling:** the cluster's Health page says when the autoscaler of an autoscaled pool has not run for five minutes, with the reason, instead of showing the pool as autoscaled.
- **Certificates:** Health now shows "Certificate not issued" with cert-manager's reason, and notifies you when the default certificate is still missing after 10 minutes.
- **etcd snapshots:** Health now shows "etcd snapshots failing", with the reason, once a cluster's snapshots have failed for longer than the time between two. The warning leads to the Backups view.
- **GitOps:** Health now shows "Repository not synced" with the engine's message, and notifies you when Argo CD or Flux has not synced the repository for 10 minutes.
- **Notifications:** a failing management cluster etcd backup is announced once, and again when it succeeds. A snapshot where only deleting older ones failed no longer counts as a failed backup.
- **Proxy and Site CA:** the interface certificate's ACME requests, webhooks and ntfy go through the saved proxy, and trust its CA and the Site CA. Email connects directly and trusts both.
- **Proxy and Site CA:** the appliance's backup targets, S3 included, and the Sigstore check of kubeadm templates go through the saved proxy and trust the Site CA.
- **Clusters:** a VM stopped by hand, or locked by a backup, restore or migration, now keeps its machine from replacement for up to the host outage grace. The `VMsNotRunning` message says when.
- **Clusters:** a VM moved out of its cluster's pool now shows as `VMLeftPool` and keeps its machine from replacement for up to the host outage grace.
- **Templates:** a copy of a template that keeps its tags now shows as `TemplateDuplicate`, naming both VMs.
- **Templates:** with template refresh off, a cluster that needs a template the pool lacks now shows `TemplateMissing` with the reason `RefreshOff` and the command that builds it. It stalled unnamed before.
- **Clusters:** a VM whose cores, memory or boot disk were changed by hand in Proxmox VE now shows as `VMDrift`. The message says the change is lost on replacement.
- **Sign-in:** the realm chosen in the interface is used for a user name with an @ of its own, unless the name ends in a realm.
- **Proxmox VE:** a cluster without quorum shows "Proxmox VE has no quorum, changes wait" in the management cluster's health. Machines of offline nodes stay held and a stalled deletion names the quorum.
- **Appliance:** an apply, removal or other OpenTofu run that writes state now refuses at once when the disk is too full. It names the free and needed space and the `pct resize` fix.
- **Management cluster:** an apply no longer fails at once when a chart registry is briefly down. It runs again, up to three times in all, as it already does after an etcd stall.
- **Installer:** a run after an install was cut off before the software went in names the empty container and the `pct destroy` command, instead of failing in the upgrade script with no reason.
- **Installer:** an upgrade cut off while staging no longer applies the stale OpenTofu or Proxmox VE CA files it left, and a failed upgrade script gives its message.
- **Installer:** a run on a container whose upgrade was cut off while moving the software aside goes on, and the upgrade script undoes it.
- **Installer:** a run that turns into an upgrade says that `--pve-entry` was ignored, and a kill can no longer cut the saved answers short.
- **Appliance:** a failed rollback keeps the old release set aside so the next start or upgrade undoes it again.
- **Appliance:** the interface shows an upgrade by `install.sh` that was cut off. An upgrade asked for in the interface that cannot begin now shows why instead of only logging it.
- **Management cluster:** its Helm releases keep their last 10 versions, so repeated upgrades no longer pile up release Secrets in its etcd.
- **Management cluster:** the automatic upgrade waits until every management node answers, so that it no longer reboots a second control plane while one is already down.
- **Appliance upgrade:** a download cut off by a power loss no longer counts against the free space the next upgrade needs.
- **Management cluster:** a restore of its etcd late in a session is no longer cut short by the session's ticket, and an automatic upgrade of it is no longer capped at two hours.
- **Appliance upgrades:** an upgrade whose updater was killed no longer leaves the interface showing "updating". The updater's unit now undoes a cut-off upgrade and restarts the interface.
- **Appliance:** a second upgrade request queued while an upgrade runs no longer replaces the record of the upgrade that happened with a failure or "current".
- **Automatic upgrades:** the upgrade policy and the last-run record are now written whole or not at all, so a crash can no longer switch upgrades off unseen.
- **Automatic upgrades:** an unreadable policy file is logged and shown on the upgrades page, not taken for the defaults.
- **Automatic upgrades:** a failed grant no longer deletes the working upgrader user, and an existing user of that name that Kubehenge did not make is refused instead of deleted.
- **Automatic upgrades:** a deleted or disabled upgrader token is noticed within ten minutes, and Health and notifications warn. Renew or switching on again makes a new one.
- **Headlamp:** it now gets the saved proxy, but reaches every cluster's API server directly. It restarts when a cluster's address changes.
- **Headlamp:** it trusts the proxy's certificate for an outside sign-in provider, and the Site CA for an identity provider that names no CA of its own.
- **Installer:** the appliance's apt uses a proxy that only the shell's environment names, and a failed install names the proxy.
- **Site CA check:** it now also reads the chains of quay.io and docker.io.
- **Proxy errors:** an unknown certificate authority or a refusing proxy fails at once and says to check the proxy and Site CA, in downloads and the installer too.
- **Flux:** its web sign-in with an external identity provider goes through the cluster's proxy.
- **RKE2 and k3s:** nodes behind a proxy now set it up before they download their release, so the download goes through it.
- **kubeadm and Talos:** the API server gets the cluster's proxy, so OpenID Connect discovery behind a proxy works.
- **Region:** a cluster keeps the Proxmox VE region it was made with after the host joins a cluster. `--region` still overrides it.
- **Firewall lockout check:** where the API is reached through a proxy, on a port other than 8006 or at an address that is no node's, the check warns that it cannot judge and no longer refuses.
- **etcd snapshots:** a snapshot dated ahead of the clock no longer holds back the schedule or takes the place of a real one when pruning.
- **Reboot readiness:** the etcd record's age is counted on the checker's own clock, so a skewed clock no longer blocks reboots for good. After a restart, a record is fresh once it changes.
- **Sign-in:** a ticket refused within five minutes of a renewal reads as nodes that disagree about the time, not as an ended session.
- **Template builds:** the clean-up of leftover builds uses each node's own clock.
- **Installer:** the Proxmox VE API address field says that port 8006 is used unless one is typed.
- **Appliance export:** an install with only the backup volume can export and import too, and is reminded to export. Import then recovers from the volume.
- **Import:** it carries the apply count, so the apply after an import is no longer refused as older than the management cluster.
- **Setup:** where a management cluster already runs, the review and the installer say to restore it and no longer advise removing what it uses.
- **State file:** a cut-short state is named as such, not blamed on the passphrase, and the copy OpenTofu keeps is offered when it can be read.
- **Backups:** a snapshot that was stored but whose older snapshots could not be deleted now counts as taken, with a warning, and the next one follows at the usual interval instead of every 15 minutes.
- **Certificates:** a control plane of under three machines with certificates expiring soon is no longer told to delete its machine. It is told to restart the server or run `kubeadm certs renew all`.
- **CLI:** when `etcd-backups restore`, `recreate` or `recover` stops waiting early, the error now says the run goes on in the appliance and points to the Runs page.
- **Restores:** a restore step still running on a node after a controller restart is waited for, and no control plane is started under it.
- **Removal:** a removal cut off part way can be run again, and an apply waits until it has ended.
- **Certificates:** `install.sh --certificate` puts the certificate and key in place together, so a cut-off leaves a pair that starts.
- **Deleting a cluster:** a deletion held only by removing its etcd snapshots now gets `DeletionStalled` after 20 minutes. It names the wait and the failing error in the interface, the list and the CLI.
- **Appliance:** the state export is now due again after any applied settings change, such as a management upgrade, so a restore no longer rolls the management cluster back.
- **Backups and etcd snapshots:** a nearly full backup volume deletes the oldest snapshots beyond `keep` minus one to make room for the new one. Lowering `keep` frees room at the next try.
- **Volume snapshots:** a holder VM that cannot be made, such as on a node that is down, no longer stops the cluster's add-ons or readiness. The failure is reported and retried.
- **Restore:** an appliance restored from an older backup refuses to apply or take over a management cluster that a newer release made. The error names both releases and says to upgrade first.
- **Management cluster:** when it does not answer, the interface and the troubleshooting guide say to start its VMs, then to restore or recreate it from a snapshot, instead of applying it again.
- **etcd snapshots:** a deleted cluster's snapshots no longer fill the backup volume for good. A month after deletion, all but the newest are removed, and that one stays until you delete it.
- **Removal lists:** `proxmox_objects`, the install check and the uninstall guide name every user, group and role the module makes, including `kubehenge-tokens`, and the backup volume's VM.
- **Automatic upgrades off:** the answer names the user and roles it could not delete, and the guide names the four upgrader roles.
- **HA:** a cluster gone from Kubernetes has its HA resources and rules taken out of Proxmox VE.
- **Abandoned removal:** when a node that holds volumes is offline, the left-behind record names the volume owner VM and the node.
- **Removal retries:** the tries before the abandon grace ends have a time limit and warn with the error.
- **Restarts:** an interface restart after an apply no longer leaves Proxmox VE HA or automatic upgrades off.
- **Restarts:** a controller restart after a zone move no longer skips the CSI plugin's restart.
- **Restarts:** a controller restart during a Talos node upgrade, a token removal or a state import no longer leaves a node waiting for a reboot, a stuck token or an import that refuses its retry.
- **Restore:** a worker VM that a management cluster restore forgot keeps its address, held until the VM is deleted, and is never renamed. Holds need **Nodes' boot logs** on.
- **Restore from an export:** recreating the management cluster on a new appliance no longer fails with a stale state error after the etcd restore.
- **Restore:** the admission webhook now refuses a different etcd restore request while one is unfinished, as the interface does. Restores through kubectl or GitOps can no longer pause the cluster.
- **etcd restore:** a restore that recovery finished or undid after a failure now says which, "etcd was restored, the cluster runs again" or "etcd was not changed, every control plane runs as before".
- **etcd restore:** a kubeadm, RKE2 or k3s control-plane VM that runs but whose guest agent does not answer is replaced, as one that is off, so it no longer stops the restore.
- **etcd restore on RKE2 and k3s:** starting the nodes again enables the service the restore had disabled, so a node comes back after a reboot.
- **etcd restore:** a controller restart during a restore no longer leaves the cluster paused or loses a reset's copy of etcd, and the restore's leftover files and receiving pod are removed.
- **Machine deletion:** a machine stuck deleting because its VM holds a lock, such as a backup's, now says so and names the lock.
- **Interface:** a cluster with a stalled upgrade, because a new machine never came up, can again be deleted, changed, and have machines replaced or deleted, in the interface and the CLI.
- **Talos:** a template build whose pod was killed no longer leaves an unfinished VM that blocks every retry. A refresh removes such a VM once it is older than a build can take.
- **Talos upgrades:** an upgrade that cannot reach Image Factory or use the talosconfig is tried four times, then reported as failed with its reason, instead of showing "Upgrading" for ever.
- **Setup:** the review says one Proxmox VE cluster holds one Kubehenge install, and the docs say so too.
- **HA release:** switching HA off releases only the install's own clusters, never those of a pool nested under it.
- **Uninstalling:** with several installs made by hand, the docs say to remove each by its module state.
- **etcd snapshots:** once a minor upgrade of the control plane completes, one snapshot is taken at once. A snapshot is labelled with the oldest version running.
- **etcd snapshots:** snapshots already in the target stay listed, downloadable and restorable in the interface and CLI after snapshots are switched off.
- **etcd snapshots:** an object left without its checksum by a failed upload is no longer counted among those kept, and is deleted by the next prune.
- **etcd restore:** a single control-plane VM that is off now says to start it in Proxmox VE and ask again.
- **Docs:** the kubectl form of a snapshot restore, the steps to bring back a deleted cluster and what happens to volumes after a restore are written down.
- **Docs:** the steps to restore a lost appliance, how to rotate an ACME external account binding and what a backup older than 30 days shows are written down.
- **Backups and encryption:** a deleted key Secret no longer gets a new key made over it. The cluster is held with a condition and an event until the Secret is restored.
- **Backups:** the backup volume's store removes upload files a killed pod left behind, and no longer leaves an object without its metadata.
- **Management cluster:** its etcd now gets the 8 GiB quota and hourly compaction that other clusters have, instead of etcd's 2 GiB default.
- **Upgrades:** a stalled or held upgrade can be fixed forward or taken back to the version the control planes run, whichever way it is started.
- **Upgrades:** a machine that stalls on a cluster nobody changed now raises `MachinesStalled`.
- **Runs:** an upgrade stays on the Runs list while it runs or is stalled.
- **kubeadm, RKE2 and k3s nodes:** once a node has joined, its boot log copy runs every five minutes instead of 15 seconds. Nodes from an older template keep the old pace until it is refreshed.
- **kubeadm, RKE2 and k3s nodes:** the first boot log copy after every reboot is made at once.
- **CLI:** `cluster` and `appliance` commands sign in from `KUBEHENGE_URL` and `KUBEHENGE_PROXMOX_TOKEN` for one run, with no login file. `KUBEHENGE_CA` names the CA, as `--ca` does.
- **CLI:** `settings set` and `settings apply` send an unchanged settings file too, so a rerun after a failed apply works.
- **CLI:** a change to a paused cluster ends once it is stored and says it takes effect on resume, instead of waiting.
- **CLI:** `release pin` without `--yes` and `boot-log --refresh` with no answer from the controller now exit non-zero and say why.
- **CLI:** `cluster list --node` with no match prints an empty list and exits 0. `cluster delete` of a cluster already gone, and an upgrade to the version it runs, say so and exit 0.
- **CLI:** `cluster upgrade` and the certificate commands refuse at once when standard input is no terminal and `--yes` is missing.
- **CLI:** a restore or recreate rides out failed polls for 5 minutes. `--timeout` sets the wait of `etcd-backups take` and `restore`, and of `boot-log --refresh`.
- **CLI:** `appliance etcd-backups take` and `template create` ask again after a failed poll, and say the snapshot or build goes on when they stop.
- **CLI:** warnings, the upgrade's list and question and a run's log go to standard error. Ctrl+C and SIGTERM print one line and exit 130 and 143.
- **CLI:** `kubehenge cluster timeouts` refuses a timeout under a second, which the interface would have read as no timeout at all.
- **CLI:** `kubehenge template create` with several `--node` values while signed in says it needs a Proxmox VE API token, instead of saying you are not signed in.
- **CLI:** `cluster create`, `change`, `upgrade` and `delete` wait until the cluster is ready, upgraded or gone, and exit non-zero with the reason on failure. `--no-wait` returns at once.
- **CLI:** `cluster etcd-snapshots restore` follows the restore the same way.
- **CLI:** `cluster wait NAME --for ready|upgraded|deleted` waits for a change made elsewhere, such as by GitOps.
- **CLI:** `appliance upgrade`, `settings set` and `settings apply` wait until the run ends and exit non-zero when it failed or rolled back. `cancel` waits too.
- **CLI:** a wait keeps going through errors the controller retries, shows each once and names the last at the timeout. A cluster that is not found ends it at once, as success for `deleted`.
- **CLI:** a refused API token says to make a new one. A password login that has ended says scripts should use an API token, which lasts a year.
- **Interface:** the skip link and the reason tips have a background. Field borders are easier to see, and a stale glance is dashed instead of faded.
- **Interface:** an empty sign-in field takes the focus. Inline option forms take the focus, close on Escape and give it back.
- **Interface:** the palette, list filters, upgrade steps and run state announce changes. The palette keeps the highlighted option in view.
- **Interface:** scrolling logs take the keyboard, and a blocked Download shows its reason on focus.
- **Interface:** below 1100px an open runs sheet takes the focus and leaves the page under it out of the tab order. Hiding it gives the focus back.
- **Interface:** a "Keyboard shortcuts" item in the account menu switches off the single-key shortcuts. Ctrl K keeps working.
- **Interface:** when the Proxmox VE session ends, the sign-in opens over the page instead of replacing it, so a half-filled form and its typed values stay once the same user signs in again.
- **Interface:** the node checkboxes line up. The Templates actions and the top bar links, including API tokens, stay on one line on windows around 1440 and 1280 pixels wide.
- **Setup:** a time zone check that gets no answer no longer marks the zone wrong or blocks the form. Only a refusal does.
- **CLI and interface:** a write that times out, or gets no answer, says the request may still be running. The CLI says to check before running it again.
- **Interface:** a dialog cannot be closed while its write runs.
- **Setup:** the cloud-init images start on the one shared storage that holds ISOs, when the Proxmox VE cluster has one, so a cluster VM that restarts or migrates to another node finds its ISO.
- **Networking:** a bridge that lists no MTU now takes the smallest MTU of its ports, as Linux does. A cluster MTU of 9000 on a bridge over a jumbo-frame bond is no longer refused.
- **Health:** the management cluster's Health says when the saved Proxmox VE certificate is the API's own certificate, since a renewal then breaks the connection. It is a note, not a warning.
- **Volumes:** volumes of extra StorageClasses on node-local storage now count for worker placement and the volumes-without-worker report.
- **High availability:** control planes join HA only when the default and every extra class storage are shared, and the HA condition names the local one.
- **Storage:** a cluster whose storage holds no disk images is now refused when it is created or applied, however that is done, instead of failing later at the clone.
- **Local storage:** in a cluster with no workers, a new control plane now goes to a node whose volumes have no control plane running. The `VolumesWithoutWorker` condition reports any left without one.
- **Delete:** deleting a cluster now also removes the volumes of its extra StorageClasses on node-local storage. It waits up to 24 hours for a shared storage that is inactive on every node.
- **Deleting clusters, templates and failed installs** no longer fails when one storage is unavailable. Deleting a machine no longer stalls when another storage on the Proxmox VE host is unavailable.
- **Cluster checks:** when node addresses fall outside the gateway's network, the refusal now names the gateway too, since a mistyped gateway is the usual cause.
- **Proxmox VE HA:** a control-plane VM that is already someone else's HA resource is left alone, with a warning event naming it. A cluster with no usable HA node shows `HARulesPending`.
- **Installer:** a failed install no longer leaves its container's address looking taken, so a retry gets the same address.
- **Installer:** on a network with only an IPv6 subnet, the installer now offers that subnet and its gateway for a static IPv6 address.
- **Installer:** on an Open vSwitch node whose default route leaves by a tagged internal port such as `vlan20`, the container now goes on that bridge and VLAN instead of untagged.
- **Volume owner VM:** a volume owner VM still listed under a node removed with `pvecm delnode` now gets a message naming the node and the `mv` command that fixes it.
- **Health:** a volume claim waiting for a volume shows the provisioning failure's reason. A claim whose resize is failing shows "resize failed" with its message.
- **etcd restore:** the finished message says volume data is not restored and later disks and volumes stay as they are.
- **Volumes:** a volume owner VM renamed or moved out of its pool by hand is put back, not replaced. Holder VMs renamed by hand are found by their tag and named again.
- **Clusters:** a storage deleted in Proxmox VE now sets `StorageUnavailable` with the reason `Missing`. `VMsNotRunning` names a stopped VM's bridge that its node no longer has.
- **Cluster delete:** a node-local storage inactive on the owner VM's node, or on an offline node with force, is reported as left behind. The owner VM stays then, so no disk is lost unchecked.
- **Setup:** saving settings no longer fails because a workload storage that was saved earlier is one the signed-in user cannot see. Only a new or changed storage is refused, a saved one is a warning.
- **Network setups:** a link-local IPv6 gateway such as fe80::1 no longer marks node addresses as outside the network. A VNet not yet applied in Proxmox VE is refused by name.
- **Setup:** a workload storage that does not exist or takes no disk images is refused.
- **Template builds:** a storage that is not active is refused, and so is a build VLAN on a VNet that tags already. QinQ VNets count as tagging.
- **Addresses:** pod and service ranges keep clear of the control-plane endpoint, the load-balancer and DNS addresses, and each other.
- **Setup:** the appliance's backup job prefers a storage on every node, and the install warns when only a node-limited one is left, since an HA move would fail the backup.
- **Proxmox VE versions:** the installer and management cluster setup now check every online node. They refuse, naming the node, while one runs a release older than Proxmox VE 9.
- **Host reboots:** the reboot-ready answer now places each management etcd member on the node its VM really runs on. A VM moved by HA or by hand no longer lets a reboot stop the management cluster.
- **SDN simple zones:** a simple-zone VNet is refused when VMs may run on more than one node, as nodes never reached each other. Use a VLAN, VXLAN or EVPN zone, or one node.
- **Disk room:** creating a cluster counts free space only on the nodes its templates can be cloned to. Space on a node the template cannot reach no longer hides a shortage.
- **Disk room:** the warning counts only those nodes too.
- **Cluster removal:** a node-local storage that an online node lists as not active now stops the volume sweep with an error naming node and storage, instead of leaving its volumes.
- **Templates on node-local storage:** host choice now judges the build machines clone from, so a scale-out no longer stalls. The weekly build skips nodes with inactive storage.
- **Templates:** `kubehenge template` on a one-node Proxmox VE now defaults to the node's own storage when no shared storage takes disk images, instead of asking for `--storage`.
- **Cluster tokens:** a token that an administrator regenerated, or gave an expiry or privilege separation, is made again by Kubehenge, once an hour at most.
- **Cluster tokens:** a disabled user, or one holding what an administrator added, is left alone and reported.
- **Cluster tokens:** Health links to the token section of the troubleshooting guide, which says what Kubehenge repairs and what you do.
- **Extra StorageClasses:** the token test covers their storages, and the full-storage warning covers them too and names the one that is full.
- **Proxmox VE token or CA:** a new CA or token now restarts the controller, the management cluster's CSI plugin and each cluster's cloud controller manager and CSI plugin, which read them once.
- **Network:** an interface MTU above the one a VNet's SDN zone gives, 1450 for a VXLAN or EVPN zone unless the zone sets another, is now refused instead of passing as 1500.
- **IPv6:** a link-local IPv6 gateway without a node address range is refused with a message that says to give one.
- **IPv6:** a GitOps ssh:// source with an IPv6 address now matches its known_hosts line, which before was always refused as for another host. The interface shows an IPv6 API endpoint in brackets.
- **IPv6:** a registry mirror given as an IPv6 address in brackets is accepted.
- **IPv6:** a BGP router at the API endpoint is refused however either address is written.
- **Volumes:** deleting a cluster's `<name>.proxmox-token` Secret no longer makes a second volume owner VM. The one in the cluster's pool is kept, and a `TokenReplaced` event says the token was made again.
- **Volume copies:** a record of a restored or cloned volume stays until its volume is deleted, and a skipped malformed record is logged with its name.
- **Health:** the "VM firewall not written" warning no longer shows while a new node's VM is being cloned, and it names the machine as the rest of the interface does.
- **ACME:** after a day of failed orders the interface tries once a day and keeps warning, where it used to stop for good.
- **ACME:** a cancelled DNS-01 order removes its `_acme-challenge` record.
- **ACME:** a new contact email or a changed external account binding registers a new account on the next order. Before, a changed binding was saved but never used until ACME was switched off and on.
- **ACME:** changing the public address to an IP while ACME is set is refused.
- **Interface certificate:** the appliance CA's certificate renews daily while running.
- **Notifications:** a target that did not take a notice gets it again, with a delay that doubles up to an hour. A Resolved notice that no target took is retried too.
- **Notifications:** a notice no target took in a day is raised again while its problem holds. The Administration page shows a rejected recipient.
- **Notifications:** the Administration page no longer waits on a slow target, and webhook and ntfy redirects count as failures.
- **Notifications:** an error when closing the connection after a sent mail no longer sends it again, and one rejected recipient no longer blocks the others.
- **Notifications:** email to a remote server that offers no encryption (STARTTLS) is refused.
- **Monitoring:** switching it off and on again installs over its kept custom resource definitions instead of reporting `AddonConflict`.
- **Monitoring:** before it uninstalls, only the definitions its chart ships, and none of another Helm release, are labelled as its own.
- **Add-ons:** a held chart update is released only by a change to settings that add-on uses, not by any setting of the cluster.
- **GitOps:** removing an engine waits while the cluster's kubeconfig is missing, instead of dropping the chart and leaving Applications stuck terminating.
- **Add-ons:** switching on monitoring, logs, backups, Istio or Rancher with Kyverno enforcing updates its pod security exemption at once, not when the upgrade window opens.
- **Monitoring:** switching it off while the cluster's API does not answer waits for it, and no longer blocks the cluster's other add-on changes.
- **GitOps:** with kubectl or the CLI, switching GitOps on or changing its repository or credentials needs the right to get the cluster's `<name>-kubeconfig` Secret, as in the interface.
- **Interface:** Headlamp's open watch, log and exec streams close once a user loses the right to the cluster's kubeconfig, and the kept sign-in goes with them.
- **Interface:** Headlamp's kept sign-in is also dropped on the first 401 and when the cluster leaves Headlamp's list, so the next request signs in afresh.
- **Interface:** reads of a cluster follow a changed API server address or CA, even when the token stays the same.
- **Interface:** a damaged deploy key no longer hides a cluster's GitOps keys. They show "Key unreadable" in place of the key.
- **Backups:** the etcd backups' and the backup volume's credentials are renewed daily once under 30 days remain. A failure to renew warns at 14 days.
- **Cluster Mesh:** a failing mesh step no longer stops the cluster's other add-ons.
- **Cluster Mesh:** switching the mesh off on a cluster that cannot be reached keeps the record that its mesh objects are still to be removed.
- **Cluster Mesh:** the namespace's mesh CA goes once no cluster there has the mesh on.
- **Cluster Mesh:** a Cilium cluster id that another cluster of the namespace holds is refused, whether it comes from kubectl, GitOps or the interface.
- **GitOps:** a rotated repository credential reaches the cluster within half a minute, and a missing token names its Secret.
- **DNS servers:** a change of the cluster's DNS servers now replaces the nodes, as a change of the MTU or the search domains does, so running nodes no longer keep the old resolver.
- **Talos node names:** with a name prefix, a Talos node's host name now carries the prefix, as its VM's name and the other distributions' host names do.
- **Search domains:** the search domains also reach nodes whose `nmcli` names the connection type `ethernet`.
- **Proxy:** a changed proxy address, password or authority restarts the operator, the Add-on Provider for Helm and the controller, which kept the old one.
- **Setup:** the DNS check fails only when every server answered and none resolved the name. It also checks the proxy host and warns when a server that denies a name comes first.
- **Setup:** a proxy host that nodes cannot carry, such as one with an underscore, is refused. A proxy that answers 407 is reported once as asking for a login.
- **Setup:** the proxy address defaults to the Proxmox VE host's proxy, without its credentials.
- **Management cluster:** the DNS servers are set in the nodes' resolver, in order, next to the search domains.
- **Template node check:** when the templates cannot be listed, the template node condition becomes Unknown with the error, not the last verdict.
- **Disk room:** a shared storage counts only on a node the cluster may use.
- **Templates page:** one VM whose configuration cannot be read is shown as unread, and no longer fails the page.
- **CLI:** `token create --help` names `-o json` as the form for scripts.
- **Cluster deletion:** a deletion no longer stalls when Cluster API had already removed one of the cluster's finalizers.
- **Templates:** building one creates the template pool when it is missing, or names the pool and the right it needs, Pool.Allocate, when creating it is refused.
- **Addresses:** the address guard no longer holds up a new machine's address when Proxmox VE reuses the ID of a VM deleted moments before.
- **Management cluster:** an apply or upgrade now names the clusters that are busy first, and the automatic upgrade waits until none is.
- **Management cluster:** restoring etcd while clusters are busy needs a confirmation, **Restore anyway** or `--yes`.
- **Management cluster:** trying a failed apply or etcd restore again names the busy clusters first, as the forms do.
- A node's memory bar on the health page shows its use as Kubernetes metrics report it, and says so. Without metrics it shows the VM's figure, and says that.
- A rollout shows as one change in progress on the health page, with no warnings for the machines being replaced. The cluster's conditions, the Health tab's count and a leaving node's row follow suit.
- **Certificates:** a certificate authority for the ACME server that holds no PEM certificate, or holds a private key, is now refused whichever way it is set, as the interface already did.
- **CLI:** `cluster addon enable`, `addon disable`, `backup-schedule` and `pool set` no longer overwrite a change made meanwhile. A cluster that changed ends the command with a line saying to run it again.
- **Cluster tokens:** a deleted cluster Proxmox VE token is replaced within about 10 minutes. The cloud controller manager and CSI plugin restart with the new one.
- **Workers:** deleting a worker twice, or from two places at once, now shrinks its pool once. A second request is refused as already being deleted.
- **Clusters:** a cluster being deleted now refuses every change through the API, not only in the interface. Deleting a cluster made again under the same name leaves the new one.
- **Backups:** a restore or backup is refused while another of the cluster runs. So is a restore of a backup being deleted, and deleting a backup a restore reads.
- **Management cluster errors:** the interface and the CLI say whether it refused, was not trusted, refused the credential, denied the account or timed out, with the next step.
- **Policy denials:** an admission policy's refusal of a management cluster request is shown in its own words, not as a missing right.
- **Report a problem:** a saved-settings finding no longer hides a newer failed run's report.
- **GitOps:** the deploy key is shown only for the repository it was made for, so moving GitOps to another repository no longer shows the old key to register there.
- **GitOps:** a Secret of your own named `kubehenge-repository`, `kubehenge-oidc-client`, `kubehenge-gitops` or `kubehenge-flux-web` in `existingSecret` is now refused, as Kubehenge deleted it on every reconcile.
- **Clusters:** clusters such as `web` and `web-ingress` no longer share Secrets. The CA and token Secrets are now `<cluster>.ingress-ca` and `<cluster>.proxmox-token`.
- **Management cluster:** a workload pool over 43 characters is refused at install, in the chart and in the controller, since the clusters' Proxmox VE user IDs would not fit.
- **Clusters:** a cluster whose Proxmox VE user ID reached 65 to 68 characters with the realm now gets a short one. The kube-vip proxy of a 40-character cluster name now fits a label.
- **Certificates:** a domain or add-on host name with non-ASCII letters is refused with advice to use punycode, whichever issuer is chosen. Capitals and a trailing dot are accepted everywhere.
- **Credentials:** white space around a pasted credential, ACME DNS token or etcd backup access key is removed when it is saved.
- **Backup targets and identity providers:** endpoint and issuer URLs are checked alike on every path, by the chart's pattern and length. A backup prefix folder may not start with a dot.
- **Identity providers:** claim names such as URLs or `realm-roles` now work in Flux's web sign-in. A claim name with `]`, a comma or white space is refused everywhere.
- **Worker pools:** a label or taint key prefix must be a DNS name. Adding a pool counts the node name prefix, so the form refuses a name that is too long.
- **Interface address:** with ACME on, an address without a dot is refused. A name in other letters is told to use punycode.
- **GitOps:** an Argo CD admin group with a space or comma is now taken, and a Git path or revision may be any name git accepts, whichever way it is set.
- **Installer and interface:** one host name check serves both, and a Proxmox VE address such as `https://-:::` is refused.
- **Templates:** the command line checks `--node`, `--storage`, `--bridge` and `--pool` as the interface does.
- **Backups:** a restore with a long name now shows its volumes, and a backup key that leaves no room for its metadata file name is refused.
- **Sign-in:** a cluster's `oidc` variable set through kubectl, GitOps or the CLI is now refused for a repeated issuer, an issuer with a query, or a CA without a PEM certificate, as in the interface.
- **Identity providers:** the site CA is no longer added for a public issuer such as Google, Entra ID or Okta, so signing in works again. An unreachable provider keeps its last saved answer.
- **Sign-in:** a cluster's API server now refuses an OpenID Connect token whose user name or any group starts with `system:`, whatever the prefixes, so an empty prefix can no longer grant `system:masters`.
- **Clusters:** an etcd restore is refused while a Kubernetes upgrade rolls out, in the interface, the CLI and through kubectl.
- **Management settings:** applying the settings form no longer undoes what another administrator applied since it opened. It is refused with "the management settings changed meanwhile".
- **Spec recipients:** removing an extra recipient re-seals the stored specs, so the removed key no longer opens them. If that fails, send the same request again.
- **Talos upgrades:** a wait for etcd quorum, or a machine that does not join or go, fails the upgrade after an hour and names the member or machine.
- **Busy clusters:** the refusal says what clears the busy state: unpause the cluster or remove the stale annotation. The automatic management upgrade raises a notice while it waits.
- **Cluster deletion:** the interface checks again that the cluster is not busy, and takes the deletion annotation back when the delete is refused.
- **OIDC providers:** each all-clusters provider gets its own five seconds to answer the public-issuer check at a save.
- **Credentials:** replacing a stored credential from a form opened before another administrator stored it is refused, with "the credential changed meanwhile".
- **Clusters:** a finalizer or an etcd snapshot or defragmentation request added while the controller was writing is no longer dropped. A request made during a run waits for the next run.
- **Upgrades:** the interface and `kubehenge cluster list` show the version the machines run, `from -> to`, for an upgrade made with kubectl or GitOps too.
- **Upgrades:** a second minor step waits until the control plane has reached the first.
- **Upgrades:** refusing a lower version now says that Kubernetes cannot go back and a backup restores the older version.
- **Health:** a pod that is still starting shows as a change in progress, not as healthy, and raises no warning before its five minutes to start are up.
- **etcd restore:** a restore is refused while a Talos node upgrade runs. While a restore runs, spec changes and Resume are refused, and kubectl also refuses a delete and a node image rollout.
- **Talos upgrade:** a node upgrade under way waits while a restore runs or the cluster is paused, and carries on after.
- **Delete:** deleting a cluster that is restoring etcd or upgrading a Talos node is refused through kubectl too, and `kubehenge.dev/allow-deletion` no longer lifts the refusal.
- **Node image rollout:** a rollout requested with kubectl is refused while the cluster is busy, as the interface does.
- **Release pins:** the API server refuses an edit of the `kubehenge-release-pins` ConfigMap with a malformed line, a Talos pin or a dropped pin in use. It refuses deleting it while a pin is in use.
- **Release pins:** the check covers only lines an update adds or changes, so a label edit or an old bad line no longer blocks it.
- **Release pins:** two administrators adding or removing pins at once no longer see a "cluster changed" error.
- **Clusters:** creating a cluster, or changing its node OS or version, is refused through kubectl and GitOps when its VM template does not exist.
- **Clusters:** creating a cluster whose machines no node can hold, or whose disks exceed thick storage, is refused through kubectl and GitOps in the interface's words.
- **Autoscaler:** deleting the ConfigMap `kubehenge-autoscaler` no longer blocks every change to machines. The controller makes it again at once, and the autoscaled clusters' entries come back.
- **Certificates:** a deleted or unreadable cluster CA Secret no longer gets a new CA made over it. The cluster is held with the condition `IngressCAGone` and an event until the Secret is restored.
- **Template builds:** a request key in the template requests ConfigMap that does not read is dropped with a warning in the controller log, and the other requests build as usual.
- **Node customisation:** an empty or malformed audit webhook kubeconfig, or an empty node file Secret, marks the cluster `NodeCustomisationInvalid` and rolls no nodes.
- **Talos upgrades:** a failed node upgrade shows on the Health page, in the cluster's verdict and in notifications, with how to try again.
- **Talos upgrades:** a node that is not Ready after its reboot is uncordoned, so Try again no longer leaves it cordoned.
- **Talos upgrades:** the health check no longer replaces a node while it reboots for its upgrade.
- **Talos upgrades:** a failed drain or quorum read counts as a try. A finished install is not repeated after a quorum wait.
- **Management cluster upgrade:** an upgrade that crosses a provider version no longer stalls with a provider left on its old version.
- **etcd disk slow:** the warning now judges a member's recent syncs, so a slow start no longer keeps it raised for hours on a disk that is fast now.
- **Health:** a pod no longer shows as failing while its node's kubelet is still starting and has not yet read the cluster's services.
- **Health:** a control-plane roll no longer warns that one Proxmox VE node runs most control-plane machines while a new machine stands beside the old one.
- **Health:** a k3s control-plane roll no longer warns about the machine it has just removed, and its scaling shows as a change in progress.
- **Health:** the Gateway API and Rancher registration show as waiting, not failed, while a cluster's API gives no answer, such as while its only control plane is replaced.
- **Health:** a control plane condition that is false for less than two minutes shows as a change in progress, not as a warning.
- **Health:** a k3s cluster no longer shows etcd as unhealthy for up to 10 minutes after one missed check. The next check comes within two minutes.
- **Health:** a k3s, RKE2 or Talos control-plane roll no longer warns that the machines are out of date in the moment between the new machine being ready and the old one leaving.
- **Health:** a pool that waits for the node of a new machine shows as scaling, not as "not available". A pool being removed says so.
- **Health:** a control-plane roll no longer warns about etcd or the control plane's components while the last word on them is about a machine that has left, or just after the new machine is ready.
- **Health:** a node whose Talos is upgraded in place no longer shows as cordoned or not ready while it reboots.
- **Health:** a crash loop counts as an error after two minutes, and an installed add-on that is not ready warns after five. Until then both show as a change in progress.
- **Health:** a failing etcd check of the API server counts as an error only once etcd has been unhealthy for two minutes.
- **etcd snapshots:** a scheduled snapshot that falls due while the cluster's API or the backup volume gives no answer is tried again 15 minutes later, and warns only if there is still no answer then.
- **Health:** a node whose kubelet is restarting no longer shows its clock as off. The check compares each lease with when the API server wrote it, not with the appliance's clock.
- **Health:** Cilium's own startup taint no longer shows as one the pool does not set.
- **Firewall:** a node no longer comes up without its network card when the VM firewall is written while it boots. The flag on its network cards now waits two minutes after the VM starts.

### Removed

- **Build network settings:** the Build bridge, VLAN, address, gateway and DNS settings, the `template_refresh` options and the `kubehenge template` flags for them. A request that sends one is refused.

### Security

- **Images:** the images Kubehenge ships are built with Go 1.27.5, and the providers and CSI controller with Go 1.26.12, which fix the standard library vulnerabilities in the earlier releases.

## [0.6.1] - 2026-12-06

### Highlights

- **Shared Headlamp on a new appliance:** it starts before the first cluster exists, instead of restarting every 5 seconds.
- **CLI on a cluster with CIS hardening:** `cluster addon` and `cluster backup-schedule` work on it again.

### Fixed

- **Shared Headlamp:** it starts on an appliance with no cluster yet. It no longer restarts every 5 seconds until the first cluster exists.
- **CLI:** `cluster addon` and `cluster backup-schedule` read a cluster that sets a single value or a list, such as CIS hardening or allowed nodes, instead of failing.

## [0.6.0] - 2026-12-03

### Highlights

- **A new interface frame:** a rail of clusters on every page, a cluster header with one main action, and Health that puts faults first, each with its fix.
- **Rebuilt pages:** Create cluster, Options and first-run setup have short labels. The wizard and setup number their steps and end on a review of what you set.
- **Blocked actions show before you start:** an action that cannot run now is off with its reason, in the interface, the CLI and the API alike.
- **Offline template builds:** AlmaLinux and Rocky Linux templates are built by a VM with no network card.
- **API tokens and Report a problem:** manage your own Proxmox VE tokens from the user menu or `kubehenge token`. A failed run names a known cause with its fix, or offers a redacted report.

### Added

- **`kubehenge cluster create NAME`:** `--class`, `--version` and `--workers` build the wizard's request and the server fills in the rest.
- **`kubehenge cluster backup` and `restore`:** they make and restore a backup through the interface's calls.
- **Options:** each dialog links to its docs section.
- **`kubehenge cluster pause`, `resume`:** a cluster can be paused and resumed, and a cluster shows Pause or Resume, also in the command palette.
- **Create cluster steps:** each step is in the address, so the browser's Back goes back one step and asks before leaving with answers. Enter moves on from a field.
- **Create cluster summary:** Confirm leads with what you set and the addresses. The defaults are one click away.
- **`kubehenge cluster list`:** a REASON column gives the reason a cluster needs attention. A NODES column, `--node` for one Proxmox VE node's clusters and `-o yaml` are new.
- **`kubehenge appliance status`:** it shows the management cluster and when the interface certificate expires.
- **`kubehenge appliance ready-for-reboot`:** it lists every node with its state and the reason it must wait.
- **Add pool:** refuses a pool the node addresses cannot hold, as the server does, and warns where free memory is short. It shows the labels and taints the pool takes from the cluster.
- **Pool names:** `control-plane` is refused as a pool name in the web interface and the admission webhook.
- **Plan:** each change in Review plan can be removed, and Discard asks first. A new pool reads as one pool with the machines it adds.
- **Confirmations:** Upgrade anyway, Apply now and the kubeconfig download each ask first and say what they do.
- **Timeouts:** pool and control plane timeouts are number fields in minutes, with a range.
- **Backups list:** `kubehenge cluster backups list NAME` shows a cluster's Velero backups, as a table or with `-o json` or `-o yaml`.
- **Roll out now:** a built template moves the clusters on its line to it at once, from the page, `kubehenge template rollout` or an annotation. It waits while one of them is busy.
- **CLI dry run:** every `kubehenge cluster` command that changes a cluster takes `--dry-run`, which prints the interface's plan, its steps and warnings, and changes nothing.
- **CLI cluster settings:** `cluster addon enable` and `disable`, `cluster backup-schedule`, `cluster pool set` with machine sizes, and `cluster machine boot-log` do what the interface does.
- **CLI management settings:** `appliance settings` lists and sets every setting of **All settings**, and `appliance notifications` manages the notification targets.
- **CLI whole settings:** `appliance settings get` prints every management setting as YAML or JSON. `appliance settings apply -f FILE` saves an edited file through the interface's checks.
- **Plan markers:** a cluster with a waiting plan shows "Plan staged" in the sidebar, and the Pools table shows "Staged:" beside each value a plan changes.
- **Delete pool:** deleting the only worker pool warns in its dialog, and the deleted pool stays in the table marked "Staged: delete".
- **Scale:** reopened with a plan waiting, it marks each staged value, such as "Now 4, staged 5".
- **Server down:** the sign-in page and the console's frame show while the server does not answer, with a countdown, and recover by themselves.
- **Palette icon:** a command palette icon in the bar at narrow widths.
- **Machine actions:** Replace and Delete are off on a paused or upgrading cluster, and Replace on a control-plane node of a cluster with fewer than 3. The menu says why and the API refuses the same.
- **Upgrade header:** the Upgrade button shows before it opens that no newer version or VM template exists, with a link to Templates.
- **Paused cluster:** a Paused badge in the header, with a line on what waits.
- **Upgrade dialog:** shows the running and the planned version apart.
- **Backup key:** Add-ons warns where a key is missing, and Confirm fixes backups and etcd snapshots by the same button.
- **Field limits:** number and text fields stop at the most the server takes, such as 40 characters for a cluster name and 4094 for a VLAN tag.
- **Menus and dialogs:** a button or menu item that is off says why in text beside it, not only on hover. The create wizard says "Fill in Basics first" under its greyed steps.
- **FIPS mode:** RKE2 clusters on `rocky-10-fips` and `almalinux-10-fips` are supported with Canal. They are tested on Rocky Linux 10, and their machine changes on AlmaLinux 10.
- **New namespace:** a cluster can be created in a new namespace, which the controller makes, from the wizard, the CLI and the API ([clusters.md](clusters.md#more-namespaces-for-clusters)). Headlamp's sign-in covers it.
- **Slow storage warning:** the management cluster's health says when its storage is too slow for etcd, which makes requests time out.
- **More StorageClasses:** a cluster's `storageClasses` variable adds classes beside `proxmox`, each a name and a Proxmox VE storage. The wizard's **Storage classes** row and `cluster create -f` set them.
- **API tokens:** a page in the user menu and `kubehenge token` list, create and revoke your own Proxmox VE API tokens. New ones are privilege-separated, expire after a year and show their secret once.
- **Report a problem:** a failed run shows the action. It names a known cause with its fix, or offers the redacted bundle and the prefilled bug form.
- **Management bundle:** `kubehenge diagnose --management` writes the management cluster's bundle with the run log, failed pods, events and provider logs.

### Changed

- **`kubehenge cluster scale`, `pool set` and `pool delete`:** a pool may be named as the interface shows it, such as Workers. `pool delete` asks for `--yes`.
- **`kubehenge cluster upgrade`:** a version more than one minor ahead is refused before the checks and the question.
- **`kubehenge` help:** the root help says which sign-in each command takes and `cluster create` shows the smallest request.
- **`kubehenge` messages:** `login` names the user, an unknown flag points to the help and a declined prompt ends its line.
- **`kubehenge machine cordon`:** its help says "Stop new pods", as the interface does.
- **Cluster page:** Kubeconfig and Talosconfig say they are saved and give admin access, and Open run is smaller than the status.
- **Cluster page:** the tabs drop their shortcut numbers, so a tab's only number is its count.
- **Interface:** the theme button shows the theme, the palette says Create cluster and the fleet filter also matches a status.
- **Backups:** the dialog of a cluster without backups reads Set up backups.
- **Health, sign-in:** CPU use says cores, the token field says where to make a token and the demo says any user works.
- **Clusters:** a cluster with a plan not applied in this browser says "Plan not applied" in the list.
- **Plan:** it stays in the tab across a reload, and the control planes it shows are the count asked for.
- **Create cluster:** it asks before a link, Back or a reload loses what was entered.
- **Health:** a waiting automatic upgrade reads "Automatic upgrade waiting".
- **Demo:** the etcd record stays fresh, so "Ready for reboot" no longer waits for a check that never comes. Its warnings name machines and dates that exist.
- **Refused token:** a cluster whose Proxmox VE token is refused says so on its own Health. The advice names the node, the command and where to grant a privilege.
- **Explanations:** Health explains Cluster API and its conditions. The certificate pages say how to get the installer again and when to pick each source.
- **Management cluster help:** the backup dialog, ntfy, Repair access and timeouts each explain themselves. An etcd disk warning ends on a fix.
- **Upgrade dialog:** while an upgrade runs, its version reads "upgrading" in place of "running". `kubehenge cluster list` shows the running version, then the one it goes to.
- **Administration, Templates:** Newest marks the newest current build of a line, never an older one. The node field names the nodes that are offline, and the build fields say what they do.
- **Administration, Templates and Certificates:** the demo's times follow the site's zone.
- **Create wizard:** the worker field is labelled Scaling, and a version that is not offered says what is used in its place.
- **Talos:** the release box is shut when nothing newer is on offer.
- **Administration, Activity:** a cluster change lists its settings without a second "changed".
- **Upgrade dialog:** each check gives a short verdict, and its Info says why and what to do first. Removed APIs are judged against the chosen version, in the CLI too.
- **Create wizard:** a machine field says when the chosen add-ons raise its least memory or cores. Confirm says the backups and snapshots will not run without a key, and its links open the key field.
- **Add-on memory:** control planes with monitoring, logs, Kyverno, Istio, Headlamp and a load balancer need more memory, as 4 GiB filled up under RKE2.
- **Memory minimum:** the interface and the server ask for the new minimum.
- **Administration:** it opens on the appliance, with the installed version, any newer release and the upgrade beside them.
- **Release check:** a failed check shows as a fault, with when it last looked and Check again.
- **Appliance upgrade:** a running upgrade names its steps and counts up its time. The page reloads once the new version answers.
- **Management cluster health:** problems come first, worst first, each with one remedy and any command on its own line. A cluster that does not answer says why and has Retry.
- **Management cluster settings:** they fold into a summary with Edit. Apply again and Retry sit beside the state they act on.
- **Management cluster apply:** a running apply shows its stages and how many resources it has changed, with the log one click away.
- **State passphrase:** it shows whether one is set, with a button to set or remove it.
- **Runs API:** an apply or a removal reports its stages. The upgrade view reports the last release check and the upgrade's steps.
- **Interface frame:** every page sits in one centred column. The Runs panel is a drawer that starts folded and stays as you leave it.
- **Top bar:** it shows the management cluster's state.
- **Fleet list:** a distribution column, a capped table and a Hosts column. Fleet-wide faults sit above the table.
- **Fleet filter:** it matches only words the row shows, such as name, state and host. Paused is a badge.
- **Fleet faults:** each is one line with a Fix button that opens up to three steps. Administration shows the same faults.
- **Fleet rail:** the rail of clusters shows on every page. Under 900px a top bar button opens it as a drawer.
- **Fleet table:** beside the rail it folds the distribution under the version, so it fits from 1024px up.
- **Running:** the top bar's Running entry names the run under way with its phase and a live clock.
- **Runs where they belong:** a cluster, Templates and the management cluster show their run's steps done, current and next. The first error is pinned, with the log one click away.
- **Run steps:** a management cluster apply or removal and a template build report their steps from what they already log.
- **Cluster header:** one primary action, two neutral ones and a More menu with the downloads. Pause says it acts at once and asks first.
- **Palette:** it holds the support bundle and the CA certificate, and finds actions by everyday words such as new, update, remove and renew.
- **Keyboard:** a skip link leads past the bars. A closed dialog or palette gives the focus back, and menus move with the arrow keys.
- **Addresses:** /login, /setup and an unknown Administration page lead to their page.
- **Cluster Summary:** it drops what the header shows, sets the rest in columns and gives add-on changes their own card.
- **Cluster Health:** faults come first, each once with its next step. Empty panels fold, and the raw conditions sit behind one "For support" disclosure.
- **Health events:** the event source is a set of buttons.
- **Machines:** both tables have headings and aligned columns, each machine shows its pool, and "Add pool…" is the primary action.
- **Fix and Details:** a fault's button says Fix only where it opens a command, a setting or a link, and Details elsewhere.
- **Nodes that do not answer:** a Proxmox VE node that does not answer is a fault with its fix. It names the clusters it touches and is never ready to reboot.
- **Node certificates:** a node's fault shows the command that renews its certificate. The token fault names the CA file's source.
- **Tables:** Health and Machines no longer clip on wide screens, and a taint keeps its value.
- **Certificates on Health:** Health shows when certificates expire.
- **Template builds:** an AlmaLinux or Rocky Linux template is built by a VM with no network. The appliance downloads and checks everything first.
- **Build form:** a bridge, VLAN and address are asked for only when building a Talos template.
- **Weekly refresh:** it builds through the same path, and its job has room for the medium.
- **Appliance upgrade:** it signs everyone out, scheduled upgrades too, and open pages show the upgrade's steps. A failure stays on screen with its reason.
- **Blocked actions show before you start:** an action that cannot run now is off with its reason, such as "Upgrading to v1.37.2", instead of failing after the form.
- **Blocked actions, where:** template builds, the management cluster's apply, removal, upgrade, snapshots and restores, the appliance upgrade, and creating a cluster with no VM template.
- **Cluster actions:** scale, upgrade, pools, options, add-on changes, pause, resume, delete, backup, restore and the etcd actions are blocked the same way.
- **Blocked reasons:** each names the run in the way and links to it. The buttons return by themselves once it clears.
- **Palette:** Ctrl K lists each action once with the same reason, and the ones that are off last.
- **CLI:** `kubehenge cluster upgrade`, `scale`, `pause`, `resume`, `delete`, `backup`, `restore` and `etcd-snapshots take` print the reason and stop before asking anything.
- **Buttons that are off look off:** one off for a stated reason is flat and dashed in every theme. It shows the reason on hover and on keyboard focus.
- **Wizard steps:** steps not yet reachable stay quiet, and Back is not shown on the first step.
- **Refused from every route:** the interface, the CLI and the API refuse a new cluster while the management cluster is busy or no Proxmox VE node answers.
- **Busy clusters:** a cluster that is upgrading or under another change refuses further changes with the reason. Pausing stays free.
- **Backups:** backing up and restoring wait while Velero does not answer.
- **Administration** pages hold what acts on one object. Every old address still works.
- **Appliance** holds Kubehenge's release and upgrades, the interface's address and certificate, and the export of its state.
- **Management cluster** holds its health, settings, admin credentials (kubeconfig and talosconfig), state passphrase and removal.
- **Certificates** keeps the DNS-01 credential every cluster shares.
- **Management cluster, Edit** opens the settings on a view of its own, with each node address numbered.
- **Templates:** Build now and Unpin ask once. A build with an older kernel than the previous one says no cluster moves to it.
- **Templates schedule:** it links to where it is changed. An empty refresh time zone says it follows the site's, and the CPU type offers Proxmox VE's types.
- **Certificates:** each source's help sits by its label, and a change says the browser may ask again.
- **Notifications:** Escape cancels a credential's form.
- **Settings check:** Confirm calls the settings valid only after the server checked these very settings. It says so when parts of them do not run.
- **Address check:** Next on Network has the server check the addresses, so another cluster's address is refused there.
- **Node OS:** one without a template is shown disabled, unless you may have the template built.
- **Start from:** a cluster's version that is no longer offered gives way to the nearest newer one.
- **kubeadm control plane:** its default memory is 5 GiB, not 4800 MiB.
- **Network step:** it reads in one column in order at every width, with units on VLAN, MTU, multiqueue and prefix.
- **`kubehenge cluster upgrade`:** a missing `--version` says the command to run. `pool add` works as `pool set`.
- **`kubehenge release` and `template`:** a missing kubeconfig says to set KUBECONFIG, without client-go's advice.
- **`kubehenge appliance activity`:** times show as the interface does, in local time.
- **`kubehenge appliance health`:** off the appliance it says to run it there or pass `--cert`.
- **`kubehenge cluster export`:** a spec without Secrets starts with "# Secrets: none".
- **Review plan:** the machine effect shows per change. A limit that cannot be met stops Apply, and webhook findings show in full.
- **Options:** Volume snapshots, Istio and the other switches are Turn on and Turn off buttons that stage like every Edit. Upgrade Talos is disabled with "No newer release".
- **Time zone:** the backups and automatic upgrades dialogs share one field that searches the list.
- **Backups schedule:** a daily backup takes a time of day. A cluster whose backups run shows its access key as set.
- **Backups page:** Back up now, Restore and Delete show why they are disabled beside them. Set up backups says why it cannot open.
- **Delete backup:** one backup is deleted with a plain confirm.
- **Defragment etcd:** asks once before it runs.
- **Restore:** Limit by type is a list of common kinds to tick.
- **Cards:** the spec download sits with the backup summary, and the snapshots table sits in the etcd snapshots card.
- **Narrow windows:** the Runs drawer closes with Escape. The backups, templates, machines and nodes tables fit their cards and drop their least useful columns in a narrow window.
- **Build template:** the Kubernetes version and CPU type are choices, with Other to type a value that is not offered.
- **Next node refresh:** it names the build the move takes when the window opens, not the first one after the current build.
- **Setup:** Cloud-init images start on a storage that allows ISO images alone, where there is one.
- **Proxmox VE CA fix:** the health fix fetches the CA from a node and installs it in one command. The etcd disk fix no longer repeats the advice the fault already gives.
- **Reboot readiness:** `kubehenge appliance ready-for-reboot` lists a node that does not answer as Unknown, as the interface does.
- **Single sign-in:** one `kubehenge login` now covers `template` and `release` too, through the interface's checks. Without a login they use their token or kubeconfig, and the error names `kubehenge login`.
- **Keyboard:** a closed dialog gives the focus back to the control that opened it. A menu opens with the arrow keys from its button.
- **Not found:** an unknown address shows a page that names it, with a link to the clusters.
- **Palette:** it finds documentation, renew, rotate and sign out by those words.
- **Activity:** a long value breaks inside its card at 1024.
- **Cluster pages:** pool menus, Backups and the etcd limit stay off with their reason mid-upgrade. Row menus open upwards at the window's bottom.
- **Options:** each row says in a few words what it does, and switching a setting back drops it from the plan.
- **Runs:** a run without a log says so.
- **No workers left:** scaling every pool to zero warns in the interface and through kubectl, and needs accepting. `kubehenge cluster scale` prints the same warning.
- **Certificate:** using ACME asks first where it replaces a certificate, and the demo no longer changes the certificate.
- **Passphrase and backup forms:** they say what is wrong with each field before Save is tried.
- **Edit settings:** leaving with unsaved changes asks first, and the demo's storage is now one the form offers.
- **Templates and release pins:** a blocked button shows its reason on the page.
- **Health:** counts show only when something is short, the Fix and Details links follow the text, and messages name clusters and control-plane nodes in plain words.
- **Health fixes:** a command comes with a copy button, the CA fix downloads the installer first, and a token that lacks a privilege says how to act.
- **Activity:** it can be searched and filtered by person and cluster, and its details read as sentences.
- **Command line usage:** every usage line writes its placeholders in capitals, the cluster as `NAME`, and a command run without a required flag says which one and where the help is.
- **One output flag:** every command that prints data takes `-o, --output json|yaml`, and `--json` is gone.
- **One file flag:** commands that write a file name it with `-f, --file`, which replaces `--output` and `--out` there.
- **No stray logger notice:** a command no longer prints controller-runtime's "log.SetLogger(...) was never called" notice and stack trace.
- **Hidden controller flags:** their placeholders are in capitals too.
- **Plan bar:** it sits inside the content column at a steady height, names the first two changes and counts the rest, and the page ends above it.
- **Plan lines:** a pool resize reads "Workers pool: 4 cores to 8 cores", the firewall is one row in words, a new pool's labels and taints are named, and long values show only what changes.
- **Review plan:** more room under the checks, Health reads as a label, and the Change row has no empty circle.
- **Narrow widths:** the bar fits, tables fold their lesser columns under the name, and the rail drawer closes on Esc or a click outside.
- **Cluster page:** it marks stale figures beside its state.
- **Cluster names:** long ones wrap and show in full on hover. A failed cluster list shows once, in the main panel.
- **Node OS:** one that needs a template you may not build says so in the list.
- **Menus:** a row's menu stays inside the window, flipping up or left near an edge.
- **Demo:** a strip says what the demo does not do, and every change, download and boot log shows off with "Not in the demo" before it is tried.
- **Administration:** the interface certificate is on Certificates, the backup target key on Backups, and the template build schedule is edited on Templates.
- **Plan wording:** the sidebar, the cluster list and the pool and option rows say "In the plan", as the bar does.
- **Runs:** a cluster change panel is named by what it changes and has one "Open run" link. A run page shows Events only once there are some.
- **Hints:** the audit log, Velero key and certificate health hints are cut or moved behind the info button.
- **Clusters:** etcd snapshots and the VM ID range can be changed on Options after creation.
- **Create cluster:** Confirm says "Incomplete: key missing" when backups have no key, with the fix on the same step. Runs has a visible Hide button at narrow widths.
- **Upgrade review:** the Webhooks risk is shown once, at "Accept the risks". The stale-tab notice is a panel, and the first-run page is centred.
- **Machines:** the menu and the result heading both say "Stop new pods". Placement lists only the nodes the cluster uses.
- **Backups page:** the edit dialog drops its hint lines. A known cluster database timeout reads in our words, with the raw text under Detail.
- **ACME HTTP-01:** the challenge is answered through a temporary Ingress of Traefik's class in the certificate's namespace, not a Gateway API route, so it holds beside any application's own Ingress.
- **Failed runs:** a failed run says how many of its steps finished and whether Try again runs them all again.
- **Light theme:** green and amber text on the selected row is easier to read.
- **Stale data:** data kept while a read fails is shown in grey at full contrast, no longer faded.
- **Command palette:** its field shows a focus ring.
- **Fault list:** below 1000 px wide each fault stacks its title, place, cause and Details, so a long cause wraps as normal text.
- **Phone top bar:** the management cluster's state shows as its icon, and the pages sit on a row of their own, so every control stays on screen down to 320 wide.
- **New namespace in the wizard:** a taken or reserved name is refused at the field with the reason, as through kubectl. A typed name is kept when you switch away and back.
- **Creating in a new namespace:** Confirm marks the namespace as new, and Create shows making the namespace, then creating the cluster. A refusal takes you back to the field.
- **Namespace shown:** the cluster page and the list show each cluster's namespace.
- **Setup network step:** fields come in groups, with the ones most sites leave empty folded under Optional.
- **Setup review:** changed settings come first and the defaults sit behind a fold. A failed first run offers Retry and Edit settings.
- **Management cluster page:** the credential and passphrase boxes fit a narrow screen, and actions that cannot run during an apply are off with their reason.
- **Management cluster page:** the upgrade notice sits in the Management cluster card. The passphrase dialog marks nothing until Set is pressed.
- **Templates guide:** a new section says how fast a disk etcd needs and links to the etcd disk slow warning.
- **Setup:** a first run on an IPv6-only network starts on IPv6. Where two bridges or two image storages fit equally, the field stays empty and offers both.
- **Cluster options:** each option shows its state first, as a switch. Off stages at once with Undo, and on opens any fields under the row.
- **Blocked options:** one that cannot change shows disabled with its reason. A dialog says what a change does to the nodes in one line.
- **Page width:** pages with the side rail use up to 140rem, so tables fill a wide screen. Forms keep a readable width.
- **Create wizard:** the steps are numbered with a tick or a mark, and Confirm lists every fact under the step that sets it. A step that waits for a storage access key is marked at once.
- **Add-ons and Policies:** add-ons are rows with a switch and their memory cost. Settings few clusters change sit in a closed **Advanced** group on each step.
- **Setup steps:** the steps are numbered with a tick once done. Rarely changed fields sit in a closed Advanced group on each step, which opens on a problem.
- **Company network:** the proxy, the Site CA and the mirrors are one group on the Network step.
- **Setup review:** values you set sit under linked step names and defaults in one block. **Skip to review** appears once every step is valid.
- **Backup targets:** a new target is typed into a draft and joins the list once complete, so an empty entry never blocks the review.
- **Restore:** the restore button sits in the setup panel's head, not in a panel of its own.
- **VM ID range:** the first run offers a free block of 1000 IDs from 100000 up, which no guest holds, and which you may change or clear.

### Fixed

- **Machines:** a resize shows the memory in GiB as the form asks for it.
- **Health:** the dates in the conditions and events read as local dates.
- **Health:** a pod its controller replaced no longer needs attention when the kubelet turned it away at start-up or it failed while being deleted.
- **Node OS templates after 0.5.9:** clusters made before 0.5.9 could not scale, upgrade or replace machines, as their templates need new tags. The controller now builds a missing template line itself.
- **Template healing:** it builds one line at a time, with the settings of the pool's newest build, and retries a failed build later.
- **Cluster Health:** it says when machine changes wait for a template, and whether that build runs or failed and why.
- **Templates page:** a template whose tags name no line shows as an unused old build, no longer as Talos Linux, and keeps Delete.
- **Template build failures:** the text says in plain words what the log excerpt holds.
- **Failed management cluster apply:** when a wait hook gives up, the log shows the end of the failed pod's log. The error names the provider and the reason.
- **Pod Security warnings:** the Cluster API operator now runs at the restricted level, so restarting it prints no warning.
- **Templates page:** on a narrow window the VM templates table drops its detail columns, so Delete stays in view, and the last automatic run sits in the list above it.
- **Management cluster upgrade:** it no longer fails waiting for the providers. Kubehenge started a distribution's providers again while the upgrade had stopped them.
- **CLI health:** `kubehenge appliance status` shows the management cluster's health as the interface does, Healthy, Degraded, Down or Not answering, and `-o json` carries it as `health`.
- **CLI certificate:** `appliance certificate self-sign`, `appliance-ca` and `reset` ask before they replace the certificate, and `--yes` skips the question.
- **CLI templates:** `template delete --build` with a build that does not exist fails and names it.
- **CLI sign-in:** a flag that only the direct way takes, such as `--pool`, no longer makes a signed-in command say it is not signed in. The error names the flag and what it needs.
- **CLI paused clusters:** `cluster upgrade` and the changes of `cluster scale` and `update` tell that a paused cluster carries out nothing until it is resumed.
- **Built templates:** a built template is offered to new clusters as soon as its build succeeds.
- **Secrets labelled for a cluster:** the interface lists them and a spec export or backup holds them. A cluster's namespace was out of its reach.
- **Extension certificate:** the certificate of the Cluster API extension has a subject, so cert-manager no longer warns that it is issued with an empty issuer name.
- **Volume copies for snapshots, restores and clones:** the copy's task is now found, so the claim binds. The proxy escaped a character of the task's name twice.
- **Kubernetes image signatures:** templates of new Kubernetes patch releases build again. Their images now also carry a verification summary, and the signature check read only that.
- **Offline kubeadm templates:** the build no longer stops with "default OCI runtime crun not found". The medium now carries crun.
- **Offline Rocky Linux kubeadm templates:** the medium reads EPEL's package lists, which are compressed with zstd.
- **Management status:** it reads "Applying 2 of 5" and links to the run while an apply goes on, and "Not answering" while the management cluster does not.
- **Create cluster:** the button, the palette and the first-cluster list say so while the management cluster does not answer. The server refuses a create, a template build and a rollout the same.
- **Stale data:** the note says how long ago the data was read.
- **Runs chip:** it names the run without cutting a word, and a failed run reads Failed and not Running.
- **Etcd backup dialog:** field errors show only after a field is touched.
- **Appliance:** a host that is not an appliance says so in a word, and the certificate source's info button stays by its label.
- **Page width:** the certificate card, notifications and the create wizard use the width of the other pages.
- **Templates:** a row no longer repeats its Used by column, and an older kernel has a short explanation.
- **Management settings:** one row of navigation, with no second tab strip.
- **Create wizard:** fewer hint lines on Add-ons, and a field's info button sits by its label.
- **Management health:** each Fix button has its own name, and the reboot list is laid out in columns.
- **Admin credentials:** the info button no longer clips the card, and the demo's refusal is a note and not an error.
- **Scale:** it refuses a count the node addresses cannot hold, and with nothing valid to send it says why its button is off.
- **Dialogs:** they scroll to and focus the first error on submit, and the blocked-reason tooltip stays inside the window.
- **Palette:** it puts the open cluster first, offers Edit entries for its options, and no longer picks another cluster's entry first.
- **Palette actions:** it adds a pool, backs up, takes an etcd snapshot, restores and reviews the plan.
- **Delete cluster:** it accepts the name with stray spaces. Download spec confirms with a toast, and a Summary machine tile opens Machines with it marked.
- **Edit limit and Restore namespaces:** they show their errors inline and keep the button off until the values are valid.
- **Machine sizes:** they have an upper bound in the class and in the forms.
- **Hosted add-ons:** an invalid host name or mail setting shows a field error instead of being staged.
- **Backup key:** the form has one submit, which says why it is off.
- **Health:** every fault opens with Details.
- **Top bar:** it fits at 768 pixels wide.
- **Registry mirrors:** each error shows on its own field, and an empty mirror says why Add to plan is off.
- **Placement and Node OS:** Placement shows no red error before a choice is changed, and Node OS says when no other OS can be used.
- **Create wizard:** the Headlamp, Grafana and Rancher host names get the same checks as the hosted add-on dialog.
- **Add pool:** an empty label or taint row stops the button with a reason, instead of being dropped.
- **Notes:** a note keeps room under the page's last row and spans a narrow window, and a failed defragment shows its error once.
- **Health:** the faults line up in columns.
- **Refusals:** inside a dialog a refusal shows in that dialog. Elsewhere it shows once, in the page flow, names the action and machine, takes focus, can be dismissed and clears on the next action.
- **Disabled submits:** Add to plan, Set, Save and the other submits say why they are off.
- **Edit settings:** Apply asks first, says it takes 10 to 20 minutes, stays off while a field is wrong and scrolls to a refusal. Cancel asks before discarding changes.
- **Cluster Mesh:** a staged mesh shows its chosen peers, not "no peers".
- **Plan count:** the count equals the lines, and removing a change takes it out of the bar.
- **Switches:** a switch turned on and off again leaves the plan.
- **Alignment:** the address refusal starts with a capital, and info buttons, Send test's reason and the Network step's fields line up.
- **Templates:** long template names wrap and show in full on hover, so rows stay apart.
- **Activity:** changes made with kubectl show up again within a minute when the management cluster is slow to answer, instead of after minutes.
- **Cluster header:** a long reason or a failed action beside its buttons wraps instead of scrolling the page sideways.
- **k3s clusters:** a k3s cluster now shows as settled and available in the interface, the API and the CLI, with its control-plane machines counted from their own conditions.
- **Dialogs:** Restore and Delete backup open centred, not at the top. Ctrl K is left to the browser while a dialog is open.
- **Clusters:** long cluster names keep a usable Cluster column, and the sidebar cuts them with an ellipsis. The Backups edit dialog's groups are plain sections.
- **Installer failures:** a failed install prints the last 50 lines of the service's journal before it removes the container. The install log says why the run gave up.
- **Setup release metadata:** a failed fetch of Sigstore's release metadata (TUF) names the fetch and its address ahead of the network or certificate error.
- **Paused clusters:** an automatic upgrade never starts on a paused cluster. Its upgrade status says Paused until the cluster is resumed, and an upgrade already running is left alone.
- **Installer network list:** a network line wraps only past the terminal's width. A long alias that fits the terminal no longer breaks onto a second line two columns early.
- **Needs attention:** a pod the kubelet turned away to admit a critical one is no longer listed when a controller owns it. Its controller makes a new one.
- **Template builds:** a build asked for in the interface no longer makes the CronJob controller warn about a Job it did not start.
- **Installer:** the appliance keeps its network's MTU. On a bridge with jumbo frames, or with `--mtu`, the container's network tools had reset the interface to 1500, so large frames never passed.
- **Installer, dropped SSH session:** a dropped SSH session no longer leaves the container locked. The installer stops creating it and Proxmox VE undoes the work.
- **Installer, small terminals:** the final screen of an install that ended with warnings fits 80 by 24 and keeps the address and how to sign in on screen.
- **Installer, VLAN bridges:** a VLAN-aware bridge whose node address sits on a VLAN device such as vmbr1.20 shows that device's subnet in the list of networks.
- **Failed management cluster runs:** the log ends with why, from the failed hook's last lines, the providers that are not ready and the latest warnings. The error line names what held it up.

## [0.5.11] - 2026-11-30

### Before you upgrade

- A cluster created with 0.5.8 or older needs its node OS template built again (**Administration**, **Templates**, or `kubehenge template create`) before it scales or upgrades.

### Highlights

- **Update check:** appliances find new releases again.
- **Installer:** it detects the node in seconds, says why it gave up, and checks the MTU and Open vSwitch bridges.
- **Chart sources:** the add-on charts install from their publishers' OCI registries. A site that mirrors them needs mirrors of `ghcr.io` and `quay.io`.

### Changed

- **Admin talosconfig:** it downloads early in the management cluster's first run, also while the run goes on and after it fails. `talosctl` can then repair a stuck first install.
- **Health:** it warns that losing one Proxmox VE node can lose every backup while no bucket target is set. Setup and Administration already did.
- **Installer CA:** it refuses the node's own certificate given as the Proxmox VE CA, and asks for the CA that signed it.
- **Installer cancel:** a cancel while Proxmox VE creates the container says so. The hint to remove the container shows only when one is left.
- **Installer:** its "Detecting this node" step takes a few seconds instead of 20 to 40, since it runs its Proxmox VE commands at once.
- **Installer:** the install log now ends with the reason when a run gives up. It used to list only the commands.
- **Installer network:** it refuses an MTU above its bridge's MTU and names both values.
- **Installer network:** it suggests the address and gateway of an Open vSwitch bridge from its internal port, as for a Linux bridge.
- **Installer output:** notices in the plain output wrap at word boundaries to the terminal's width.
- **Management cluster runs:** a failed run says whether a node answers with its Talos port closed or cannot be reached at all.
- **Chart sources:** Cilium, cert-manager, kube-prometheus-stack, Loki, Alloy, Argo CD, Traefik and Kyverno install from their publishers' OCI registries. The charts are the same.
- **Chart mirrors:** a site that mirrors their chart repositories needs mirrors of `ghcr.io` and `quay.io` instead ([Mirroring the charts](clusters.md#mirroring-the-charts)).
- **kubectl changes:** the setup's help says the list also shows changes made through GitOps or the CLI, and costs about 1 GiB of log per API server.
- **Site CA roll:** a cluster frees its place only once it is available. One that holds its place for over an hour shows as slow and keeps its place.
- **Site CA roll:** once available after its roll, a cluster takes no place again until the next site CA, even if it later becomes unavailable.

### Fixed

- **Management cluster upgrade:** upgrading a Cluster API provider no longer fails with "BackoffLimitExceeded". After a failed apply on 0.5.10, upgrade the appliance and choose **Try again**.
- **Pod Security:** the Cluster API operator meets Kubernetes' restricted level, so restarting it no longer warns.
- **Activity:** changes made with `kubectl` show within a minute after the API server's log file is rotated. They could take 6 minutes.
- **Installer proxy:** an empty `http_proxy` in the datacenter options no longer makes the installer take the next line as the HTTP proxy.
- **Update check:** appliances find new releases again. 0.5.10 published no release index on kubehenge.dev, so the check failed with 404 Not Found.

## [0.5.10] - 2026-11-29

### Highlights

- **Plainer for first-time users:** the setup, the create wizard, the help texts and the labels say what a setting does in Proxmox VE's words.
- **Setup fills in more:** node count, addresses, time servers, time zone and template build network start from what Proxmox VE answers. A **Review** step comes before **Create management cluster**.
- **Pause, resume and cancel:** a cluster can be paused and resumed, and a management cluster apply or removal can be cancelled and carried on later.
- **Clearer health and errors:** warnings name what needs attention, a run that cannot reach a node says why, and logs can be copied or downloaded for a bug report.
- **Dependencies updated:** Talos v1.14.7 and the newest releases of the tools and libraries Kubehenge builds with.

### Added

- **Version:** the top bar shows the running version, with the newest release the appliance can upgrade to when there is one.
- **Cancel**, or `kubehenge appliance cancel`, stops the management cluster's apply or removal under way. Applying again carries on from the saved state.
- **Copy log** and **Download log** on a run's progress and on a failed run, for a bug report.
- **Setup:** under the site CA's row, it lists the appliance, the management nodes and the workload clusters, each with a state such as "In use" or "From the next apply".
- **Setup status:** it and `kubehenge appliance status` name a management node that refused a host's certificate in the last failed run, such as the TUF repository behind a TLS-inspecting proxy.
- **Management cluster runs:** a run that cannot reach a node names its address and what it saw: refused, no route, or no answer ([troubleshooting.md](troubleshooting.md#setting-up-the-management-cluster-fails)).
- **Backups:** the setup check and `kubehenge appliance etcd-backups` warn that one node's loss can lose every backup without a bucket. The installer warns when backups go to a node's own storage.
- **`kubehenge cluster pause`, `resume`:** a cluster can be paused and resumed. A cluster shows Pause or Resume, also in the command palette.

### Changed

- **Setup:** it no longer asks for cluster namespaces. Set extra ones with the module's `extra_cluster_namespaces`.
- **Setup nodes:** the wizard asks for the node count (1, 3 or 5) and gives each node its own address row, filled with free addresses. A last **Review** step lists nodes, storages and addresses.
- **Setup defaults:** the template build's address, gateway and DNS servers start from the network answers, and the time zone from the Proxmox VE node's.
- **Time servers:** setup fills them from the Proxmox VE node's chrony servers, read at install and upgrade. A node with only Debian's pools keeps Talos's default.
- **Setup steps:** each step opens at its top with its heading focused, in the create wizard too. Next and Back keep the step tabs in view, and the first step has no Back.
- **Setup start:** **Set up Kubehenge** comes before **Restore from an export**.
- **Setup fields:** the MTU, search domains and node address fields show no placeholder that looks like a value already set.
- **Setup hints:** bare "Optional" hints and "(default)" suffixes are gone, and the backup volume is named once under **Backup targets**.
- **Setup choices:** they read **Label nodes' HA rules** and **Explain failed joins**, and each hint names the privilege after the effect.
- **Setup checks:** a storage's fault shows beside its field and a storage is listed once. The warning that management VMs share Proxmox VE nodes shows on Placement.
- **Setup network:** after the gateway changes, the node address hint follows it and a DNS server outside the new network gets a warning. The API address shows its error or its hint, not both.
- **Template refresh:** it runs in the site time zone, not UTC, also for settings sent through the CLI or a file. The zone is typed, with the known zones as suggestions, and others are refused.
- **kubectl changes** is on by default, so Activity lists changes made with kubectl. Untick it to turn it off.
- **Installer:** it uses the whole width of a wide terminal, so a long network line no longer wraps.
- **Wide screens:** the wizards and settings pages use a wider frame with short fields in two columns. The wizard card ends at the same right edge as other pages.
- **Help texts:** the "?" texts in the setup and cluster forms say what a setting does, without Cluster API or Kubernetes internals.
- **Labels:** **Wait for node**, **Multiqueue** and **Announce protocol** replace the old names, in Proxmox VE's words. API fields are unchanged.
- **Cluster health:** a crash-looping application pod no longer turns a cluster Degraded while its nodes, control plane and add-ons are ready. The pod stays listed under what needs attention.
- **Cluster warnings:** a cluster with no machine health checks, or most of its control plane on one Proxmox VE node, shows a warning and reads Degraded.
- **Health:** alerts and messages about a token's certificate, a missing privilege or etcd members not checked lately read in plain words. The alert's own name is behind Details.
- **Health details:** the control plane's and the cluster's raw conditions stay behind Details. Rows with no start time read "Ongoing", and a waiting automatic upgrade reads "Automatic upgrade waiting".
- **Administration, Management cluster:** saved settings are grouped as the setup form groups them and show every setting. Backup targets link to Backups.
- **Management cluster status:** Ready for reboot reads "Some wait" while a node waits, and the Proxmox VE API line reads "Nodes not reachable" while a node does not answer.
- **Backups tab:** a cluster with no backup keys says "No snapshots yet", not an error chain.
- **Backups:** they are named by when and how they were taken, and "Deleted on" reads "Expires". A backup that cannot run gives one reason, not a stack.
- **Backup schedule:** Daily, Every 12 hours and Weekly, with Custom for a cron schedule. The time zone is typed with the known zones as suggestions.
- **etcd backups:** one with no snapshot says "None yet", and an unreadable target or volume shows one state.
- **Backups, Certificates:** the "i" beside a hint sits at the hint's right edge. "Off" has no full stop, and the etcd backup dialog has shorter notes.
- **Backup key:** where the wizard says backups need a key, it says where to set it and links to Administration. Confirm has an **Enter a key** button for Velero.
- **Backup warning:** the loss of one Proxmox VE node can lose every backup. That warning shows once, under Backups, not also in Health.
- **`kubehenge cluster list`:** states read as the interface's do, such as Available, Upgrading, Degraded, Updating or Unreachable. It shows the running version, then the one it goes to.
- **`kubehenge template`:** takes the API token from `--token-file` as well as `KUBEHENGE_PROXMOX_TOKEN`, as `kubehenge login` does.
- **`kubehenge diagnose NAME`:** downloads the interface's bundle as the signed-in user, or reads the management cluster with `--kubeconfig` and `-n`. It no longer takes `<namespace>/<cluster>`.
- **Help screens:** `-h, --help` and `--yes` show without `[=true|false]`, and `kubehenge completion` is described in Kubehenge's words. Release commands such as `release keygen` still run but are left out.
- **Help text:** `--trusted-proxy`, `cluster upgrade`, `appliance take-over` and `appliance import` say what to do. `kubehenge install` says to run it as root on a Proxmox VE node.
- **Help start:** `kubehenge` says where to start and lists `install`, `login` and `cluster` first. `kubehenge serve` has one short sentence per flag.
- **Wrong arguments:** a command says what it takes and prints its usage line. `kubehenge login` refuses an address that is none before it looks at the credentials.
- **`kubehenge login`:** asks for the password without showing it when none is given at a terminal.
- **`kubehenge version`:** prints the version, as `--version` does.
- **`kubehenge cluster pool delete`:** removes a worker pool, as Delete pool does in the interface.
- **`kubehenge cluster get`:** each worker pool has a `label`, Workers for the default pool.
- **`kubehenge cluster upgrade`:** refuses a version that is no Kubernetes version and writes dates like the interface: 12 Oct 2026. Removed APIs are judged against the chosen version.
- **Firewall:** a cluster started from another that never set it starts with it on.
- **Site settings:** a new cluster's search domains and registry mirrors start from them. The Trusted CAs field says that empty means the site CA.
- **Confirm:** it warns that no backups or snapshots run until a key is stored, and its links open the key field. It has one YAML control, with the copy button inside.
- **Address families:** they read "Dual stack, IPv4 primary" and "Dual stack, IPv6 primary". Pod Security Admission and Namespace labels explain themselves.
- **Memory:** the wizard and the Add pool dialog show it in GiB, and the Cluster keeps MiB. A worker's memory and cores follow the add-ons' minimum until edited, and Next refuses less.
- **Start from another cluster:** it takes the source's Kubernetes version when still offered, else the stable one with a note. A different distribution keeps the source's version.
- **Pod security:** its Kubernetes level is named so. In Wait for node, 0 reads as waiting for ever.
- **Identity providers:** they are a section of the Policies step, so the wizard has six steps. The etcd limit shows on Confirm only when changed.
- **Help icon:** the one beside add-on resources reads as an i, and the Headlamp card no longer repeats its heading.
- **Administration:** Edit settings opens under a heading of its own with the cursor on it. Apply again is no longer the primary button.
- **Appliance:** the switch reads "Passphrase" and says what it guards. "Upgrades need the appliance" shows as plain text, not a fault, and starts with a capital wherever it shows.
- **Templates:** an older build is no longer marked "(newest)", and Newest marks the newest current build of a line. The node field names offline nodes, and the build fields say what they do.
- **Templates, Cloud-init image:** a note says what a clone's start depends on, and the choice reads "First on the node". The next build shows its zone.
- **Certificates:** the page names the CA by its common name, and the installer's certificate is "Installer certificate". Each certificate source says what it does.
- **Notifications:** Send test is off while no target is set, and the button reads "Save". Each target says what it sends and the URL fields check the address as typed.
- **Activity:** each entry shows its date and time in 24 hours, and a cluster's class reads "distribution". A "changed cluster" entry lists the settings that changed.
- **Go to or run** (Ctrl K) matches the words typed, never scattered letters, and lists actions before pages. Clusters rank first.
- **Times:** they read as day, month and time, such as "29 Nov, 02:39", in the browser's time zone, with the year only when it is not this one. A schedule's card and the demo follow the site's zone.
- **Sign-in:** the interface checks the user name and password itself and shows the message under the field. The hint "or user@realm" is gone.
- **Top bar:** it says "Version" and "In progress", and the rail and the page both say "Clusters".
- **Add-ons update:** add-on changes waiting for the upgrade window show as "Add-ons update".
- **Tables:** Machines, Health and Backups stay tables down to a window about 1100 pixels wide. At 1440 pixels the row menu stays in sight and condition names do not break mid-word.
- **Cluster names:** a cluster has one name everywhere, the name alone, and namespace/name only where two clusters share a name.
- **Header and Summary:** the header drops the namespace line, and the summary shows one short version form for every distribution.
- **Support bundle:** the button says it is preparing, cannot be pressed twice, and says when the bundle is saved or failed. A note on a download shows over the page and no longer pushes the tabs down.
- **Banner:** the banner on a cluster's page holds one link.
- **Proxy:** the wizard and Options offer the same proxy choices, and the management proxy only where the class has one.
- **Upgrade dialog:** it gives one verdict for its checks, each with a short verdict and an Info on why and what to do first. Apply now for add-on changes is on the cluster's page only.
- **Upgrade versions:** the dialog lists them, or links to Templates when none is newer, and reads "upgrading" while one runs. A second upgrade is refused meanwhile, through kubectl too.
- **Upgrades:** the header, Summary, list and sidebar show the version running now and the target as "to vX". Talos clusters label Kubernetes and Talos apart.
- **Upgrade run:** it is titled "Upgrade Kubernetes to vX", shows from and to and the time of each step, and ends with "Cluster ready".
- **Restore dialog:** it reads plainer.
- **Register with Rancher:** it starts ticked where the wizard shows a Rancher, and unticked where it would ask for details the user may not have.
- **Pod network:** a kubeadm cluster starts with Cilium.
- **Load balancer:** its addresses are disabled while the load balancer is None, except on k3s.
- **Placement:** nodes that are not reachable cannot be newly chosen. One already chosen stays shown with its state.
- **Distribution:** the field explains kubeadm, RKE2, k3s and Talos.
- **Empty rows:** an empty registry mirror, label or taint row is left out, where an empty worker label asked for a key.
- **Layout:** Certificates and GitOps cards follow the other add-ons' layout, and a field's help icon keeps to the right edge of its label column.
- **Copied from notes:** they sit under their field, and the demo's refusal shows on Confirm only.
- **Credential forms:** each hidden value has a Show button beside its field.
- **Kubeconfig:** the demo hands out one for each available cluster. A real cluster without one says it is not ready yet.
- **Demo:** clusters keep their own backup lists, and the staging cluster's history agrees with its summary. The site time zone is Europe/Zurich.
- **Scale:** it shows the same checks as Review plan, and "Accept the risks" lists the risks it accepts.
- **Running runs:** a cluster that is upgrading or replacing workers links to its running run.
- **Dialogs:** Backup and etcd dialog titles match their buttons, and "1 Secret" no longer reads "1 Secrets". The body scrolls, so Cancel and Add to plan stay in sight.
- **CIS and pod security dialogs:** they state the effect once and fold the list of pods.
- **Node timeouts:** all are in minutes, and an empty field says what it takes.
- **Boot log:** the dialog says once when the controller refuses a new read, and shows the log it has.
- **Menus:** pool menus say their changes go into the plan, and machine menus say they act at once. Cordon reads "Stop new pods", and Delete pool is no longer red.
- **Health, Cluster API card:** it names the default pool Workers and drops the object kind.
- **Options:** the tab lists its groups as cards and says why the pod network and address families have no Edit.
- **Paused cluster:** a plan for one warns that nothing runs until it is resumed.
- **Clusters:** a cluster with a plan not applied in this browser says "Plan not applied" in the list.
- **Plan:** it stays in the tab across a reload, and the control planes it shows are the count asked for.
- **Create cluster:** it asks before a link, Back or a reload loses what was entered.
- **Create wizard:** the worker field is labelled Scaling, and a version that is not offered says what is used instead. A machine field says when the chosen add-ons raise its least memory or cores.
- **Talos:** the release box is shut when nothing newer is on offer.

### Fixed

- Scaling a cluster is no longer refused when Proxmox VE answers the machine check too late.
- **Installer:** it offers an address again after a failed attempt, once nothing answers for it on the network.
- **Demo:** the templates record their hardware, as real builds do, so the Hardware column is filled.
- **Administration, Management cluster:** saved settings no longer show values the setup form detected but never saved.
- **Administration, Health:** a late etcd record reads as an age, such as "2 hours ago", and says that rebooting waits for a fresh check.
- **`kubehenge login`:** an address that needs `http://` says so, in place of Go's TLS error.
- **`kubehenge appliance health`:** its error no longer ends in two full stops.
- **Machines:** a resize shows the memory in GiB as the form asks for it.
- **Health:** the dates in the conditions and events read as local dates.

## [0.5.9] - 2026-11-28

### Before you upgrade

- Templates and cluster VMs carry at most three tags, with the hardware in the notes. Delete earlier releases' node OS templates, since clusters no longer select them.
- The management cluster's apply grants the controller `VM.Config.Network` and `SDN.Use`. Every existing cluster's nodes are replaced once.
- An appliance set up by an earlier release asks for its state passphrase once more. It then keeps the passphrase as the state's key and asks for none.
- The next apply from the interface switches automatic management cluster upgrades on. Set **Upgrade by hand** to keep them off.
- A kubeadm cluster with registry mirrors on a node OS with containerd 1.x needs its node templates rebuilt.

### Highlights

- **Persistent volumes work on shared storage.** That includes LVM on iSCSI.
- **A cert-manager the cluster already runs is used however it was installed.** Kubehenge installs its own only when it finds none.
- **Firewall changes reach running nodes in place.** The controller writes them and replaces no node.
- **Every add-on that waits says what for.** The cluster's conditions, its Health page and the CLI name it.
- **The interface shows only what it has read.** A failed read shows Unknown with its error and a retry, never a healthy cluster.

### Changed

- A working cert-manager the cluster already runs is used however it was installed. The **Use existing cert-manager** option is gone, and a cluster's `useExisting` is taken off.
- Kubehenge's controller writes a change of a cluster's firewall or security groups to its running nodes and replaces none. An edit of a VM's firewall in Proxmox VE is set back.
- A node's VM, host and Machine share one name, `<cluster>-cp-<random>` or `<cluster>-<pool>-<random>-<random>`. The `nodeNamePrefix` variable (**Name prefix** in the wizard) replaces `<cluster>`.
- The installer and `install.sh --upgrade` add a daily Proxmox VE backup job for the appliance where none includes it. The interface's warning adds it with **Create backup job**.
- Every add-on that waits says what for in the cluster's `AddonsWaiting` condition, on its Health page and in `kubehenge cluster get`. A Warning event follows each change of the list.
- A missing ACME external account binding key, DNS-01 credential or log output credential is a line in `AddonsWaiting` naming what to store. The DNS-01 issuer waits for its credential.
- Monitoring, logs and Rancher install once cert-manager is deployed, and `AddonsWaiting` names what they wait for. `GatewayAPIReady` and `RancherRegistered` say what they wait for or what failed.
- A kubelet's serving certificate request for an address that is not its Machine's stays pending. A `ServingCertificatePending` Warning event names the node and the address.
- A cluster held before its VMs are created says why: the controller's error or what its add-ons wait for.
- The interface shows a pending read as loading and a failed one as Unknown with its error and a retry. A refresh shows the fleet as the tab last read it, greyed until read again.
- `install.sh --upgrade` and `--certificate` find the cluster's appliance without `--ctid`. A plain `install.sh` upgrades the appliance on this node.
- Automatic management cluster upgrades are on from the first apply, as a Proxmox VE user with narrow roles. They stay off while a node runs libpve-access-control older than 9.2.1, and say which node.
- No cluster takes a management proxy whose address holds credentials. Each cluster that sets no proxy of its own then gets a `ProxyNotPassedOn` Warning event.
- The appliance keeps the management cluster's state key, so applies and repair access ask for no passphrase. **Administration** or `kubehenge appliance state-passphrase --require` can require one.
- `kubehenge appliance health` shows each stage, the time left and a verdict. `--quiet` keeps it silent and `--json` prints one object.

### Fixed

- A kubeadm cluster with registry mirrors comes up on a node OS with containerd 1.x.
- Switching automatic upgrades off, or removing the management cluster, deletes the upgrader's Proxmox VE roles with its user.
- Removing the management cluster stops a template build that never finished, such as one whose weekly refresh was cut off, before deleting it.
- Persistent volumes work on shared storage such as LVM on iSCSI. A Pending add-on claim shows under `AddonsWaiting` as `<add-on> has no volume: <reason>`.
- Kubehenge never takes over a cert-manager installed by hand under the release name `cert-manager`. A cluster's own cert-manager that does not work shows as `AddonConflict`.
- A cluster being deleted while it sets `useExisting` finishes deleting.
- Release pins on the VM templates page work on an appliance. So do the other pages the interface's account could not read.
- Setup refuses a Site CA that lacks the root a host's chain ends at, also when the appliance itself trusts that root. It names the root with its fingerprint and offers to add it.
- For a chain that ends at a public root, Setup names the fault, such as a certificate that is not for servers. It no longer offers to add that root.
- After a restart the appliance's interface answers at once, without waiting for the container to send traffic first.
- `pct exec <ctid> -- kubehenge` finds the command.
- Template builds retry a dropped connection to Sigstore instead of failing.
- A cluster can no longer be given the address of a management node, the management cluster's API or the appliance. The refusal names the node once the management cluster's module is applied again.
- Each of the appliance's addresses is refused on the bridge and VLAN of its own network card. Existing appliances learn theirs at the next `install.sh --upgrade` or once an administrator signs in.
- A machine whose VM lacks its address after boot says so.
- Without `managementEndpoint`, the autoscaler can no longer be put on a cluster's control planes. A cluster whose autoscaler runs there already keeps its other changes.
- A refused change of address families, bridge or VLAN says why: the API address and the pods' ranges were made for that network.
- An etcd limit can be lowered while every member's database, read in the last 18 minutes, stays under 60% of the new one. Before, it could only rise.
- A cluster that sets no proxy sends its nodes through the management side's proxy, as it already did its add-ons. The nodes trust its CA, so the cluster comes up where only the proxy leads out.
- `kubehenge template create` builds through the proxy that `HTTPS_PROXY` names. Behind TLS inspection it trusts the root CA in `KUBEHENGE_PROXY_CA_FILE`, also for repository keys.
- A kubeadm template of a Kubernetes release whose images lack Kubernetes' signature is refused before its build, naming the nearest signed release.
- capmox gives `cloud-init status` 10 seconds to exit, not 2, so a machine on a busy host no longer stays at `WaitingForCloudInit`.
- `ControlPlaneRollStalled` times a roll from its start on every distribution, also while the health check keeps replacing its new machine.
- Behind TLS inspection, a host certificate that names its intermediate in other bytes than the intermediate's own name is accepted, as curl accepts it.
- A save that keeps the Site CA while one host's chain is faulty still gives the nodes the root copies the other hosts need.
- A first save behind an https proxy whose certificate names the Site CA's root in other bytes reads the hosts through that proxy.
- Site CA faults show a name in VisibleString as text and end the host list with a full stop. The run log names the proxy certificate where no Site CA is set.
- A new cluster shows its creation stage, not Error, while its control plane boots. Later, an API that does not answer reads "the cluster's API at `<address>` does not answer".
- A restore of etcd no longer fails and leaves the cluster paused when the management cluster is briefly slow.
- Pausing or unpausing a cluster no longer waits on Proxmox VE.

## [0.5.7] - 2026-11-26

### Highlights

- **Behind TLS inspection, the device's root CA is all the Site CA needs.** The nodes trust its chains, also when an intermediate encodes the root's name differently.
- **Setup checks the Site CA before Apply.** It names the certificate that breaks a chain, under the Site CA field.

### Fixed

- A Site CA or proxy CA that holds only the TLS inspection root now works for the management nodes.
- A failed run names the node, host and issuer of a rejected certificate.
- A management cluster with a Site CA, a proxy CA or a chart mirror's CA now sets up the Add-on Provider for Helm.
- A first setup that failed behind TLS inspection now finishes on the next Apply once the Site CA is set. The appliance reboots nodes whose etcd or kubelet Talos left Failed.
- Rocky Linux template builds switch to Rocky's own servers after a failed attempt. A metalink that refuses the repository index no longer fails the build.
- The appliance stops with an error when it cannot bind a listen address. It used to log the address as served.

## [0.5.6] - 2026-11-23

### Highlights

- **The management cluster trusts the site CA.** Behind TLS inspection without a proxy, the first setup now finishes. Template builds work once the Proxmox VE nodes trust the CA as well.

### Fixed

- Behind TLS inspection without a proxy, the management nodes could not pull etcd's image. They now trust the site CA.
- OpenTofu, Cluster API's providers, charts and template builds trust the site CA, with or without a proxy.
- A first setup that failed without the site CA finishes on the next Apply once the CA is set. Before, that Apply timed out after 20 minutes.
- A changed site CA or proxy certificate restarts the Cluster API operator and the Add-on Provider for Helm on the next Apply.

## [0.5.5] - 2026-11-20

### Highlights

- **The installer asks for the interface's DNS name and certificate.** It checks the name in DNS and offers a certificate signed by the Proxmox VE CA, your own files or ACME.
- **The appliance orders and renews certificates by ACME.** It asks Let's Encrypt or your own ACME server and proves the name on port 443, port 80 or by DNS record.
- **The interface's certificate and address change with no restart.** Use the certificate page or `kubehenge appliance certificate`.
- **AlmaLinux template builds skip mirrors that are behind.** They also find their image in the vault once the mirror drops it.

### Added

- The installer asks for the DNS name people open the interface at and checks it. The summary says when the name has no record or points elsewhere.
- The installer asks which certificate the interface serves. Your own takes PEM, DER, PKCS#7 or PKCS#12 files, encrypted or not (`--cert-passphrase-file`).
- The installer says browsers warn about its certificate until they trust the Proxmox VE CA. Where another CA signed the node's API certificate, it preselects your own files.
- Administrators replace the interface's certificate on its page or with `kubehenge appliance certificate`, with no restart.
- The appliance can sign the interface's certificate with its own CA, which may sign only for the appliance's names and addresses.
- Administrators change the interface's public address on the certificate page or with `kubehenge appliance certificate address`. Certificates the appliance made follow it.
- The certificate page and `kubehenge appliance certificate acme` order the certificate from Let's Encrypt or your own ACME server and renew it. They prove the name on port 443, port 80 or by DNS record.
- A DNS provider without its credentials is refused, and the refusal names the variables it needs, such as `CLOUDFLARE_DNS_API_TOKEN`.
- The installer offers ACME as a third certificate choice, and `--acme` skips the questions. At the end it names the issuer, or says why the first order is still running or failed.
- The appliance listens on port 80 for ACME's http-01 proof. It sends every other request there to https.

### Changed

- `--cert` takes one or more files in any format. `--key` is optional.
- `install.sh --certificate` removes a certificate given through the interface.
- `kubehenge login` trusts a certificate that its `--ca` or the system's trust store vouches for. In the appliance it needs no `--ca`.

### Fixed

- Rancher's agent in a registered cluster runs its Helm operations in the shell image Rancher pins, not a default named by tag alone.
- A template build finds its pinned AlmaLinux image in the vault once the mirror's checksum file lists only newer builds.
- AlmaLinux template builds skip mirrors that are behind the publisher's own server. Such a mirror gave a build an older kernel than the build before it.

## [0.5.4] - 2026-11-19

### Highlights

- **The installer asks the network first.** IP version, network and VLAN, then DHCP, router advertisements or a static address, on screens that fit 80 by 24.
- **A failed step keeps the installer open.** Change the setting at fault and try again in the same container, without repeating the downloads.
- **Answers carry over.** An unfinished install restores them next time, and a stopped one prints the command that repeats it.

### Added

- `--yes`, `--dry-run` and `--keep-failed` ([options](install.md#options)).
- `install.sh --help` lists the options without a node, root or download.
- An install that stops with answers given ends on the command that repeats it with the same answers.
- The installer checks an address for use with its own ARP probe and says whether it found the address free, in use or not checked.
- An address that cannot work is refused with the reason: a network or broadcast address, a gateway outside the subnet, or an IPv6 link-local address.

### Changed

- The installer asks the network first: IP version, network and VLAN, then DHCP, router advertisements or a static address per version ([install.md](install.md#install-the-appliance)).
- A static address may be typed without `/prefix`. Its gateway is found from the network and kept in the address's subnet.
- An IPv4-only container takes no IPv6.
- A failed step keeps the installer open. Change the setting at fault, try again, or quit and keep or remove the container.
- A new network or Proxmox VE API setting after a failure reaches the container that is already there.
- Once a failure screen says the container is kept, only "Quit and remove it" removes it. Ctrl+C and a dropped session keep it.
- On a terminal the summary is shown unless `--yes` is given.
- The installer saves its answers (never a secret) when the install starts and restores them next time, saying so on screen. A finished install deletes them.
- A saved answer that fails the checks is dropped and named on screen. `--ctid` and `--hostname` override saved answers.
- The header shows the Kubehenge logo, and the screens fit 80 by 24.
- Without a terminal the installer prints the plan, a line as each step starts and the cause beside a failed step. A failed install's container is removed unless `--keep-failed` is given.
- Each run writes its own log, and the newest ten are kept.
- `install.sh` downloads the release once and uses the cached copy while it matches its checksum.

### Fixed

- The connection check tries the Proxmox VE API's port for half a minute after the container starts. A gateway that drops ping or answers late no longer stops a working setup.
- Machines are deleted again on Proxmox VE 9.2.31 and later.

## [0.5.3] - 2026-11-18

### Highlights

- **AlmaLinux and Rocky Linux 10.3.** Node templates move to 10.3, FIPS ones included.
- **New Talos clusters start.** A first etcd start that fails no longer leaves a new cluster stuck.
- **CLI logins last seven days.** They also survive appliance upgrades.

### Changed

- AlmaLinux and Rocky Linux node templates are built from 10.3, FIPS ones included. Clusters move to the new build at their next node image refresh ([clusters.md](clusters.md#node-image-refresh)).
- A password login by `kubehenge login` lasts seven days, set by `--cli-session-max-age`. Browser sign-ins keep their eight hours ([Sessions](architecture.md#sessions)).
- On the appliance, a password login by `kubehenge login` outlives upgrades and certificate renewals of the interface ([clusters.md](clusters.md#signing-in-and-finding-clusters)).
- A new `kubehenge login` ends the password login it replaces. A command already running switches to the new login if it is for the same address.
- `kubehenge logout` says when it could not end the session at the interface. It forgets the login all the same.

### Fixed

- Kubehenge starts etcd again on a Talos control-plane node where its start failed, as on a failed image pull. It bootstraps a new cluster's first node again and reboots any other ([troubleshooting.md](troubleshooting.md#etcd-failed-on-a-talos-node)).
- The management cluster's setup no longer times out when etcd fails to start. The appliance starts etcd again as above and notes it in the setup log.

## [0.5.2] - 2026-11-17

### Before you upgrade

- `kubehenge appliance` and `kubehenge cluster` no longer take sign-in flags or variables. In scripts, run `kubehenge login` before them ([clusters.md](clusters.md#signing-in-and-finding-clusters)).
- A password login ends after eight hours by default and when the interface restarts. In scripts that run on a schedule, sign in with `--token-file` ([clusters.md](clusters.md#signing-in-and-finding-clusters)).

### Highlights

- **One sign-in for the CLI.** `kubehenge login` replaces the sign-in flags and variables of the `appliance` and `cluster` commands.
- **Talos etcd restores finish.** A restore whose image pull failed starts etcd again, instead of leaving the cluster down.
- **Setup fills in more.** The setup page preselects up to three Proxmox VE nodes and fills in free addresses for the management cluster.

### Added

- `kubehenge login` signs in once, with a password or a token, and `kubehenge logout` ends it. `appliance` and `cluster` use it.

### Changed

- The setup page preselects up to three Proxmox VE nodes that answer. It fills **Node addresses** and **API address** with free addresses on the bridge, unless a VLAN tag is set.
- The home page shows the clusters once, without the side list that repeated them.

### Fixed

- A Talos etcd restore starts etcd again when a failed image pull leaves it stopped, instead of timing out with the cluster down. This covers workload clusters and the management cluster.
- A Talos etcd restore waits for the other control-plane nodes to rejoin etcd, and reboots one that a failed image pull left stopped. If it runs out of time, it names the node and Talos's reason.

### Removed

- The flags `--user`, `--password-file` and `--totp` of `appliance` are gone, as are `--url` and `--ca` of `cluster`. So are the variables `KUBEHENGE_USER`, `KUBEHENGE_URL` and `KUBEHENGE_CA`.
- `kubehenge login` reads `KUBEHENGE_PASSWORD` and `KUBEHENGE_PROXMOX_TOKEN`. `appliance` no longer reads `KUBEHENGE_PASSWORD`, nor `cluster` `KUBEHENGE_PROXMOX_TOKEN`.
- `--cert` and `--address` are flags of `kubehenge appliance health` alone. The other `appliance` commands reach the address given to `kubehenge login`.

## [0.5.1] - 2026-11-17

### Before you upgrade

- `kubectl delete`, a GitOps prune and a namespace delete are refused until the cluster carries the annotation `kubehenge.dev/allow-deletion` ([clusters.md](clusters.md#delete-with-kubectl-or-gitops)). The interface and the CLI set it.
- Existing clusters get the firewall at their next change, which replaces every node once. SSH to the nodes then needs a security group ([clusters.md](clusters.md#ssh-to-the-nodes)), or set `firewall.enabled: false` first.
- A cluster's certificate bundles are stored without the text between the certificates. Keep that form in Git, or Argo CD shows the cluster as out of sync ([clusters.md](clusters.md#authorities)).
- With the Terraform/OpenTofu module, an apply or destroy that removes a management VM fails until you run `qm set <vmid> --protection 0` on it. The appliance lifts the protection itself.
- Template builds now also reach `vault.almalinux.org`. Allow it where a firewall or proxy limits what the appliance, the management cluster and the Proxmox VE nodes reach.

### Highlights

- **Management cluster backups.** Every management cluster backs itself up with no setup, and can be rebuilt from its newest backup once its VMs are lost.
- **Clusters come up again** on Proxmox VE with libpve-access-control 9.2.1 or newer, and with a host name as the Proxmox VE address.
- **Firewall on by default.** New clusters get the Proxmox VE firewall on every node, and SSH to them needs a security group.
- **Site settings.** A site CA, time zone and VM ID range in Setup and Administration.
- **Setup on slow storage.** Setting up the management cluster runs again by itself after an etcd timeout, a refused download or a webhook that is not up yet, instead of failing.

### Added

- A cluster made with kubectl or GitOps whose disks do not fit its thick storage gets a `StorageLacksSpace` condition. The wizard refuses such a cluster.
- The management cluster's etcd is backed up every 6 hours onto a backup volume, with no settings. It keeps 28 snapshots, encrypted with the state passphrase.
- The backup volume is the protected disk of the VM `kubehenge-backups` and outlives every management VM. Its claim is `kubehenge-system/kubehenge-backups`.
- A bucket target keeps its own schedule and retention.
- Each snapshot comes with an export of the clusters, their classes, the Secrets Kubehenge owns and the setup settings.
- On node-local storage the backup volume attaches only during a backup, so the management VMs can migrate.
- On node-local storage, or with a single Proxmox VE node, losing that node can lose the backup volume. Setup, Administration and Health then suggest a bucket target.
- The appliance keeps an encrypted copy of the latest snapshot, its export and its key, up to 1 GiB in all. The appliance's disk warning names the copy once it nears that cap.
- **Recover…** under **Administration, Backups**, and `kubehenge appliance etcd-backups recover`, rebuild the management cluster after its VMs are lost.
- A recovery restores whichever is newer, the volume's newest snapshot or the appliance's copy.
- **Administration, Backups**, the management cluster's Health and `kubehenge appliance etcd-backups` show where the backups are and the last one. A failed backup degrades Health.
- Removing Kubehenge keeps the backup volume. The Remove dialog can delete it too, off by default, with the appliance's copy.
- The management cluster runs the Proxmox CSI plugin, with the storage class `kubehenge-management` (Retain) on its VMs' storage and a token that deletes no volume.
- A **Site CA** in Setup and Administration, and `siteCA` in the chart values. Nodes, the release mirror, backup targets and identity providers trust it unless they name their own.
- Saving a new site CA says how many clusters replace their nodes. At most four roll at once, each inside its upgrade window where it has one.
- A paused cluster takes a new site CA once unpaused.
- An expired or damaged site CA is reported on each cluster. Clusters keep the site CA they have until a damaged one is fixed.
- A site **Time zone** in Setup and Administration, and `timeZone` in the chart values. Schedules and upgrade windows that name none use it, in the wizard and through kubectl.
- Left empty or set to an unknown zone, the site time zone leaves schedules in UTC and the wizard in the browser's time zone.
- `kubehenge appliance settings` shows the site CA, time zone and VM ID range. `settings set` changes them with the checks Setup applies.
- `kubehenge cluster etcd-snapshots` lists, takes, downloads and restores a cluster's snapshots. `kubehenge cluster removed-etcd-snapshots` lists and deletes deleted clusters' snapshots.
- A site **VM ID range** in Setup and Administration, `workload_vm_id_range` in the module and `--vm-id-range` on `kubehenge appliance settings set`. New clusters and VM templates take their IDs from it.
- A cluster's own `vmIDRange`, in the wizard and **Options**. A range too narrow for its clusters and templates is refused, and a full one gives the cluster a `VMIDRangeFull` condition ([clusters.md](clusters.md#variables)).

### Changed

- The setup page creates management clusters of 1, 3 or 5 nodes. An existing one can grow to 3 or 5.
- Every dialog on the cluster page that stages a change says **Add to plan**, and the bar names each change with its numbers, such as `Workers: 4 to 60`.
- **Review plan** lists the same checks as the dialogs: addresses, memory, offline nodes, removed APIs, webhooks and health. Applying asks to accept the risks.
- The Scale dialog counts spare addresses and free memory for the pools as the change would leave them, as Review plan does.
- The cluster page no longer counts a node as ready while its Proxmox VE node is offline. Its tabs wrap on a phone.
- A cluster with a VM on an offline Proxmox VE node is degraded in the cluster list, the fleet list and the health page, with the node named as the first item.
- The default worker pool shows as **Workers**. A node's name is no longer cut short on the placement tiles.
- The Delete dialog and the control-plane warning say machines, not VMs.
- Dialogs dim the page behind them in both colour schemes.
- **HA group labels** is now **HA rule labels** in Setup, Administration, the wizard and Options.
- **Create cluster** starts from **Defaults**. After you choose a cluster to copy, each copied value is marked **Copied from**.
- In the wizard, the access key for etcd snapshots is optional.
- The wizard's Confirm step shows the firewall's state.
- In the wizard, a gateway outside the bridge's network is marked on its own field. The addresses you did not touch stay as they were.
- The wizard has a **Policies** step for the egress proxy, CIS hardening, Pod security and automatic upgrades.
- Storing a cluster's own access key in the wizard needs `Sys.Modify` on the workload pool. Without a key, etcd snapshots and Velero wait, and the wizard says so.
- A credential Secret made with kubectl is never deleted by Kubehenge or owned by its Cluster.
- The wizard starts with Velero backups on where the class offers a target, and with automatic patch upgrades. It starts with three control-plane nodes where Proxmox VE has three nodes.
- **Update node images** can be switched off when a cluster is created.
- The egress proxy offers **Management proxy** only when the management cluster has one.
- On node-local storage, Kubehenge keeps a worker on every node that holds the cluster's volumes. A replacement or a growing pool's new worker goes to such a node first.
- The `VolumesWithoutWorker` condition names the volumes whose node has no worker, what keeps the cluster's VMs off that node, and the fix.
- The create wizard and the change checks warn when a cluster has fewer workers than nodes its volumes are on.
- New clusters get the Proxmox VE firewall on every node. It opens the serving ports: the API, ingress, load balancer, NodePorts and ping, and Talos's API on Talos.
- SSH stays closed unless a security group lets it in.
- The `firewall` variable opens further ports with `ports`, and `enabled: false` turns the firewall off.
- `servingPorts: false`, or clearing **Serving ports open** in the wizard or the cluster's options, closes the serving ports. The cluster's own traffic, the security groups and the further ports stay.
- Security groups now apply before the serving ports, so a group can drop or narrow them.
- With Proxmox VE's datacenter firewall off, a cluster's firewall does nothing. The wizard, the cluster's options, `kubehenge cluster list` and the `FirewallInactive` condition say so.
- A cluster's registry mirrors, trusted CAs and release mirror can change after creation in the interface, as through kubectl. The nodes are replaced one at a time.
- A release mirror certificate that is damaged or expired is reported on each cluster and no longer stops the controller.
- A certificate bundle with a damaged BEGIN or END line is refused, with the line's number. Names, comments and openssl's text between the blocks are accepted, as in curl's `cacert.pem`.
- The proxy and chart mirror authorities are checked the same way, up to 256 KiB, and stored as the certificates alone.
- The management cluster's VMs carry Proxmox VE's protection. A run that replaces or removes one lifts it on that VM alone, and sets it again if the run fails.
- etcd snapshots are on by default for every distribution, also for clusters that never set them. Without a backup target they go to the management cluster's backup volume, encrypted.
- A cluster with a bucket target keeps its snapshots there only.
- A snapshot that would leave less than a tenth of the volume free is refused, with the condition reason `VolumeFull`.
- On node-local storage a cluster's snapshot waits up to a minute for the backup volume to attach, with the condition reason `WaitingForVolume`. It attaches while the appliance is stopped too.
- Every distribution restores from the volume, also after etcd lost its quorum.
- A deleted cluster keeps its etcd snapshots on the backup volume. The Delete cluster dialog, `--delete-etcd-snapshots` or the annotation `kubehenge.dev/delete-etcd-snapshots: "true"` deletes them too.
- The wizard and the etcd snapshots dialog offer **Backup volume** as a target, beside the bucket targets.
- On RKE2 and k3s, the distribution's own upload of its snapshots needs a bucket target.
- The setup's **Network** step shows the site's mirrors, proxy, CA and time zone in a **Site** group instead of under **Advanced**. Only the pod and Service ranges stay in **Advanced**.
- **Administration** lists its sections as links and keeps **Apply** in view while the form scrolls.
- **Edit settings** keeps the Talos image, cloud-init storage and bridge as saved and marks one no node offers. A node that does not answer no longer empties those lists.
- Node addresses in the setup take the bridge's prefix length when you leave it out, except on a VLAN, where the tagged network is not the bridge's.
- After the first setup, an empty passphrase field asks for the state passphrase, not for 16 characters.
- **Remove Kubehenge** is disabled while clusters exist and says how many to delete.
- Token, certificate and unreachable-node messages end on what to do.
- `kubehenge --help` lists only the commands an administrator runs, and `cluster create --help` has examples and names the wizard's **Copy as YAML**.

### Fixed

- `install.sh --upgrade` protects an appliance that an older installer left deletable, as a new install does.
- A dropped SSH session removes the installer's half-made container, and Ctrl+C no longer waits out the two-minute address check. A `nohup` install ignores the drop.
- `curl … | sh` asks its questions on the terminal again, instead of running without any.
- The installer prints one line per step when `TERM` is `dumb` or unset.
- A default route over a VLAN device such as `vmbr1.20` puts the container on that bridge and VLAN.
- A VLAN on a bridge that is not VLAN aware is refused, whether found, given by flag or entered in the **VLAN** field.
- Open vSwitch bridges and VLAN-aware SDN VNets take the route's VLAN.
- The installer removes only a container it made itself, also after a cancel during the template's extraction.
- A cancel during the last protection step says the appliance exists and how to protect or remove it. Ctrl+C or a dropped session on the end screen just closes it.
- After a failure the installer says what it removed and what stays, such as the downloaded template. Ctrl+C on the failure screen keeps the failure's message.
- A TMPDIR short of room for OpenTofu's download fails early, and a template storage with room is preferred over one without.
- A node with no bridge stops the installer at once, and a missing DHCP address names `--vlan` again.
- An API that serves no CA certificate gets a warning. Trusting its own certificate breaks the appliance when Proxmox VE renews it.
- `apt` in the container waits 20 seconds instead of 120 for each try at an unreachable mirror.
- The setup check refuses a host name in the Proxmox VE URL that none of the management cluster's DNS servers resolves. It warns when they and the appliance resolve it differently.
- The setup check warns when the cloud-init images are on node-local storage while the disks are on shared storage and VMs can move between nodes.
- A cluster that no longer meets a rule, such as one whose trusted authority expired, still takes annotations, labels, finalizers and changes to its other settings.
- While the controller is away, a cluster still takes labels, finalizers and `kubehenge.dev/allow-deletion`, so it can be deleted.
- The wizard's first step refuses a cluster name already in use.
- The wizard's Machines step checks machine sizes against the nodes and storage. It refuses a machine larger than any node's memory and disks beyond a thick storage's free space.
- The wizard's Confirm step shows machine sizes in GiB and TiB.
- The wizard's example for the load balancer's addresses lies in the gateway's network.
- The wizard's access key hint names the bucket folder to limit the key to.
- A node OS that is not released or has no VM template says so in its option, such as `(no template yet)`. A problem on VLAN tag, MTU or Queues replaces its **Optional** hint.
- Asking for a missing VM template says the build takes its address from DHCP unless the settings give a build address.
- The wizard selects the distribution's own load balancer until you enter an address range, then MetalLB, and marks the same one as recommended. A choice you made stays.
- A patch or `kubectl edit` that drops a cluster's pod or service ranges no longer clears them.
- A cluster in `minor` mode still takes its own minor version's patch releases where Rancher or its Talos release does not run the next minor. `AutoUpgradeSkipped` says which.
- A cluster's `storage`, `controlPlaneEndpoint`, bridge, VLAN and pod and service ranges cannot change once it exists, through kubectl and GitOps as in the interface.
- kubectl and GitOps now refuse what the interface refuses: a spec change on a cluster being deleted, an empty `allowedNodes` list, and a node listed twice or one Proxmox VE lacks.
- kubectl and GitOps also refuse a VLAN tag on a VNet whose zone tags its traffic already.
- Where Proxmox VE's certificate lacks the API's address, the installer, sign-in and token checks name what it lists and the fix ([install.md](install.md#an-address-the-certificate-lacks)).
- The setup check refuses a Proxmox VE address the management cluster's nodes cannot reach, such as an IPv6 one for nodes without IPv6.
- The management cluster installs on slow storage, where a disk sync takes seconds. etcd waits 15 s for a request instead of 7 s, and a dead leader is replaced after 5 s ([clusters.md](clusters.md#etcd-storage)).
- An apply that fails on an etcd request timing out runs again by itself.
- A chart whose install failed is installed again by the next apply. Before, the apply stopped on the release name being in use.
- A workload cluster whose Proxmox VE address is a host name comes up. Before, no node was initialised.
- Clusters are created again on Proxmox VE with libpve-access-control 9.2.1 or newer (`pveversion -v` lists it). Each cluster's user creates its own token, which that version requires.
- A cluster's VM that an administrator took out of Proxmox VE HA by hand no longer stops the cluster's HA updates.
- Setting up or applying the management cluster runs again when Proxmox VE answers a file download with "got no worker upid", instead of failing ([troubleshooting](troubleshooting.md#setting-up-the-management-cluster-fails)).
- Template builds no longer fail with `is not listed in its checksum file` once AlmaLinux or Rocky Linux publishes a new minor release. The image then comes from the publisher's vault ([templates.md](templates.md#image-checks)).
- Applying the management cluster runs again when one of its webhooks does not answer yet, instead of failing. A Talos upgrade that restarts a node causes this ([troubleshooting](troubleshooting.md#setting-up-the-management-cluster-fails)).
- AlmaLinux and Rocky Linux templates take every package from the pinned image's minor release. A newer one had made FIPS builds fail at boot.
- The health page shows why a crash-looping container stopped, also when it is opened just as the container restarts. It used to show an empty log then.

### Security

- Each node OS's cloud image is pinned by its SHA-256. A build refuses an image whose signed checksum differs from the pin.

## [0.5.0] - 2026-11-12

### Before you upgrade

- A cluster whose etcd snapshots and backups use different targets is refused at its next change of either. Point both at one target first.
- Add-on chart and value changes from a new release wait for the cluster's upgrade window, shown on its page and in the Upgrade dialog.
- Build every node template again before nodes are added or replaced. kubeadm, RKE2 and k3s nodes wait at boot for a chrony that older templates do not set up.
- A scripted `install.sh` with no terminal, on a node whose own network is static, needs `--ip <address>/<prefix>` and `--gateway`. `--ip dhcp` keeps the old default.
- Give the roles of cluster users `Pool.Audit`, as the docs' examples now do. Without it, the cluster page and a reboot say the machine has no VM.
- Export the appliance once it is upgraded. The stored cluster specs open only with its key, and the fleet warns until you do.

### Highlights

- **New installer.** `install.sh` starts a full-screen guide that asks DHCP or static, shows a summary before it changes anything and refuses an address already in use.
- **Upgrade checks.** Removed APIs and weak webhooks are found before a cluster upgrades, and an automatic upgrade waits until you accept what they find.
- **Outages and recovery.** Machines of a rebooting host are kept for 30 minutes. Appliance export and restore, and recovery of a cluster that lost quorum, are new.
- **Limited-access sites.** Mirrors for charts, releases and registries, proxies and trusted CAs work for nodes and add-ons.
- **Networking.** IPv6 and dual-stack clusters, BGP load balancing, SDN VNets, security groups and a node MTU are new.

### Added

- The installer takes `--vlan` and `--mtu` for the container's network. `--tofu <file>` installs OpenTofu from a local archive, checked against the script's checksum.
- The installer tests the gateway, the name server and the API's port from inside the container. A failure names the option to check (`--vlan`, `--gateway`, `--dns` or the node's firewall).
- SDN VNets work wherever a bridge is chosen, listed with their zone and alias. `workload_bridges` takes `zone/vnet`, with `PVESDNUser` granted in that zone.
- The management cluster's setup takes **Time servers**. Left empty, its nodes use Talos's default servers.
- The setup's pre-flight checks storages, bridges, memory, disk space, addresses and leftover objects against Proxmox VE. A failure names the node or storage and the fix, and holds **Apply**.
- The setup warns of VMs sharing nodes, of an API address that is one node's, and of pod or service ranges that overlap a node's networks. It shows the ranges chosen.
- The management cluster's health shows when the controller cannot reach the Proxmox VE API from inside the cluster.
- A Talos node drained before its upgrade reboot records the event `TalosDrained` on its Cluster.
- The weekly template build takes a node, bridge and VLAN, and the setup checks that the storage and bridge are on that node.
- The upgrade dialog warns of deprecated APIs in use that the target version removes and of fail-closed webhooks with under two ready endpoints or all on one node.
- An automatic upgrade waits, with `AutoUpgradeSkipped` and a warning event, while the checks find something or cannot read the cluster. A deprecated API counts only if called in the last 7 days.
- `kubehenge cluster upgrade NAME --version V` prints the same list and asks before it upgrades.
- **Upgrade anyway** on the Health page, `kubehenge cluster accept-upgrade` or the annotation `kubehenge.dev/acknowledged-upgrade-findings` lets a skipped automatic upgrade go ahead for one minor version.
- A cluster on a Kubernetes minor older than any offered for new clusters gets `KubernetesOutOfSupport` and a Health warning, and the appliance's notifications repeat monthly.
- `UpgradeFindingsNextMinor` and `UpgradeFindingsNextPatch` hold what the next minor or patch upgrade would hit. Changing `spec.topology.version` in kubectl or GitOps prints them as warnings, never refusing.
- A paused cluster whose certificates run out gets `CertificatesExpiring` with the reason `Paused`, and one paused for 7 days shows **Paused**, with the date, on its Health page.
- The create wizard offers etcd snapshots on its add-ons step, on by default where the class offers a backup target. A cluster started from another copies its snapshot settings.
- Certificates take an ACME server's external account binding (`acme.externalAccountBinding.keyID`), its HMAC key stored as a credential. A missing key leaves no issuer, with a `NoACMEEABCredential` event.
- The `external` issuer (`issuerName`, `issuerKind`, `issuerGroup`) uses one you run, such as Vault, ADCS or a ClusterIssuer, in place of Kubehenge's own.
- Clusters can take their add-ons' Helm charts from a mirror per repository host, with its own CA. `kubehenge charts` lists what to copy ([clusters.md](clusters.md#mirroring-the-charts)).
- cert-manager, Velero, Argo CD, Flux, Headlamp and Rancher go out through a proxy (`egressProxy`), the management cluster's or the cluster's own. Cluster ranges, `.svc` and `.cluster.local` bypass it.
- Argo CD and Flux trust a certificate authority for the Git server (`gitops.repository.caBundle`).
- The monitoring add-on takes alert receivers (email, webhook, Slack, Teams), a remote write target and external Alertmanagers. Their secrets are stored as credentials.
- Switching monitoring off keeps its volumes, as its dialog says. The docs list what monitoring, logs and Headlamp leave behind.
- **Apply now**, `kubehenge cluster apply-addon-changes` or `kubehenge.dev/apply-addon-changes` apply waiting add-on changes at once.
- `useExisting.certManager` makes the add-ons use the cluster's own cert-manager. The condition `AddonConflict` names an add-on that clashes with the cluster's own install.
- `namespaceLabels` labels the add-ons' namespaces before their first pod. The docs list each add-on's namespaces, privileges and registries.
- The interface warns administrators once the appliance's disk is 80% full, with the `pct resize` command that grows it.
- The installer protects the appliance's container, so Proxmox VE refuses to destroy it or restore over it. The docs say how to test a backup without a second appliance.
- The interface warns administrators when the appliance's address no longer matches its certificate, with the command that renews it.
- `install.sh --certificate` points this node's Kubernetes entry at the appliance's new address and prints the command for the other nodes.
- Clusters take search domains with their name servers, so a pod resolves `git` as `git.corp.example`. The wizard, `network.searchDomains` and the management cluster's setup fill them from the node's own.
- RKE2 clusters can run their node OS in FIPS mode (`almalinux-10-fips` or `rocky-10-fips`) with `fips: true` in `nodeOS`. It needs Canal, and k3s and kubeadm refuse it.
- FIPS mode stays unsupported until end-to-end tests pass on it ([templates.md](templates.md#fips-mode)).
- Load balancing has a BGP mode for routed ranges and switches that drop gratuitous ARP, which needs a worker. kube-vip announces the API address over BGP too, except on Talos.
- BGP sessions can carry a TCP-MD5 password, stored as the cluster's credential and never in a ClusterClass, chart value or `BGPPeer`. The add-on room check counts frr-k8s.
- Every cluster gets an etcd database limit (`etcd` variable, `quotaGiB` 2 to 8, default 8) and periodic compaction, so etcd no longer refuses writes at the old 2 GiB default.
- The controller reads each etcd member's database size every 10 minutes for the cluster page. Health warns above 60% of the limit or on a `NOSPACE` alarm.
- The controller defragments etcd members one at a time, followers first, inside the upgrade window. `kubehenge cluster etcd defrag` and `kubehenge cluster etcd set --quota-gib` act at once.
- A Talos upgrade waits before a control-plane node while another etcd member is unhealthy or a learner, with a message on the cluster and a `TalosUpgradeWaiting` event.
- `nodeCustomisation` adds files, boot commands, kubelet and control-plane arguments, an audit policy and webhook to every distribution's nodes, from the wizard, **Options**, the CLI or kubectl.
- A changed Secret or ConfigMap that `nodeCustomisation` names replaces the nodes that read it. The plan and Activity name the source and the roles.
- Worker pools take labels and taints that nodes keep when replaced, set in the pool dialog, `workerNodes` or `kubehenge cluster pool set --label --taint`. Changing them replaces the nodes.
- The Health page notes a worker whose taints differ from its pool's setting.
- CIS hardening can be switched on after creation, in **Options** and with `kubehenge cluster update --cis`, but not off. The dialog lists running pods that the `restricted` level would refuse.
- Every kubeadm, RKE2 and k3s node image runs chrony, checked when the template is built.
- The Health page warns about a cluster node whose clock is over 30 seconds off the controller's.
- The cluster page names the budget and pod that hold a drain. A drain that runs out of time names the pods still holding it, and always tries once first.
- The weekly build makes the kubeadm template of each running minor's newest patch release and of the next minor, and `template_refresh.kubeadm_patches` switches this off.
- Administrators pin RKE2 and k3s releases from Administration or with `kubehenge release pin`, after seeing the checksum digests. Each pin records who added it.
- Logs go to up to four more destinations beside Loki (syslog, OTLP over HTTP or another Loki), each with a stored credential and a choice of streams under **Log outputs** in the logs card.
- The management cluster's setup takes an **MTU** for its VMs' interface, 1280 to 65520, and refuses one above the bridge's.
- A cluster's `network` variable takes an `mtu` (1280 to 65520) and `queues` (1 to 64) for its nodes' interface. The wizard and the controller refuse an MTU above the bridge's.
- A failure creating a cluster's Proxmox VE pool, user, token or volume owner records a `ProxmoxObjectsFailed` warning event with the error.
- `--node` of `kubehenge template create` and `refresh`, and the chart's `templateRefresh.node`, take several nodes. The build runs on the first that is online and whose CPU runs the node OS.
- The management cluster's setup takes an HTTP(S) proxy for every download it makes ([clusters.md](clusters.md#behind-a-proxy)). The saved password is never shown again.
- Machines on a Proxmox VE node that reboots or is in HA maintenance are not replaced for 30 minutes (`RemediationHeld`), and a host removed from the Proxmox VE cluster ends the wait.
- `hostOutageGraceMinutes` sets that wait, 30 by default, 0 for no ceiling, otherwise 5 to 10080. The wizard, **Options** and `kubehenge cluster create` and `update` (`--host-outage-grace-minutes`) set it.
- The management cluster's Health says when the controller's token lacks `Sys.Audit` on `/`, which hides HA maintenance and removed hosts.
- Storage unavailable on a node running a cluster's VMs shows in Health and holds replacement of the machines on it.
- A machine still deleting after 20 minutes gets the condition `MachineDeletionStalled`, with why.
- A stuck machine can be forgotten from the interface, `kubehenge cluster machine forget` or the annotation `kubehenge.dev/forget-machine`. That is refused while its VM runs on a node that answers.
- The controller tests every token it relies on every 10 minutes, privileges included. A failure shows in Health, goes out as a notification and gives the cluster `ProxmoxAccessRefused`.
- A user whose only second factor is a security key signs in with a Proxmox VE API token (**Use API token** on the sign-in page). The session has the token's privileges and the usual limits.
- Behind a reverse proxy listed in `--trusted-proxy` (`KUBEHENGE_TRUSTED_PROXIES`), the sign-in limits count the client in `X-Forwarded-For`. `install.sh --upgrade --no-trusted-proxy` removes the list.
- The install guide covers reverse proxies. The interface needs a host name of its own, not a path prefix, and the proxy forwards Headlamp's port 8443 too.
- A cluster whose machines would clone from a template on a down node is refused at creation. An existing one shows **Template node down** (`TemplateNodeDown`) until the node is back.
- A node image refresh skips a build whose template is on a down node. The cluster keeps its build with the condition `NodeImageHeld` until the node is back.
- A cluster's network takes up to 8 `ntp` time servers, as **Time servers** in the create wizard, a Cluster or `kubehenge cluster create -f`. Nodes fall back to the hypervisor's clock.
- A kubeadm, RKE2 or k3s node waits up to 3 minutes for chrony before its bootstrap makes certificates. It stops with `clock not synced` when neither a time server nor the host clock works.
- The Health page lists a Proxmox VE node that runs the cluster's VMs and whose clock is over 30 seconds from the controller's. Users with `Sys.Audit` on the node see it.
- A Proxmox VE ticket refused seconds after sign-in reads `Proxmox VE nodes disagree about the time`. An expired release index says to check the appliance's clock.
- The docs list UDP 123 among the nodes' outbound traffic.
- The create wizard says that volumes on node-local storage stay on one node. The docs cover moving one and the "volume node affinity conflict" error.
- The create wizard warns before submit when no node it may use has the free memory. A bridge missing on the allowed nodes names the nodes that have it.
- The volume owner VM is protected in Proxmox VE and says in its description not to delete it. A cluster whose owner VM disappeared gets a `VolumeOwnerMissing` event with the old VM ID.
- A new address of the nodes, management cluster or appliance reaches every running node's firewall through its `kubehenge` IPSet, without replacing a node ([clusters.md](clusters.md#firewall)). A DHCP renewal takes a minute.
- Security groups that would cut the appliance or management cluster off the Proxmox VE API are refused and reported by the pre-flight, with the addresses to add to the IPSet `management`.
- Clusters can be IPv6-only or dual-stack on Talos, kubeadm, RKE2 and k3s with each CNI, the families chosen at creation. Unsupported until an end-to-end test passes ([clusters.md](clusters.md#ipv6-and-dual-stack)).
- An IPv6 cluster gets pod and Service ranges of its own, `fd5e:4b1c:9a20::/56` and `fd5e:4b1c:9a21::/112` unless they clash.
- Load-balancer addresses, BGP routers and DNS servers can be IPv6, and the API address is of the primary family.
- An IPv6-only cluster sets BGP's router ID, as its nodes have no IPv4 address to use.
- The management cluster and the appliance take IPv6 and dual-stack addresses too.
- Templates take VM options (`--cpu-type`, `--ssd`, `--discard`, `--iothread`, `--numa`) from `kubehenge template create`, `refresh` and the Build template dialog's **Hardware**. New builds keep them.
- Each template records its hardware in `hw-` tags, shown in the Templates view and `kubehenge template list`.
- Placement keeps a cluster off Proxmox VE nodes that cannot run its templates' CPU type, and refuses a cluster that no node can run.
- A cluster whose templates use NUMA is refused machines of one core, through the interface, kubectl and the CLI alike.
- Health warns when an etcd member's write-ahead log syncs have a 99th percentile above 25 ms, on every distribution ([clusters.md](clusters.md#etcd-storage) has a sizing guide).
- A cluster's `securityGroups` names Proxmox VE security groups and turns on every node interface's firewall ([clusters.md](clusters.md#firewall)).
- Each VM then accepts the cluster's own traffic, the management cluster's and the appliance's, and the groups accept the rest. A group that Proxmox VE lacks is refused.
- The wizard asks for the groups in the Network step, and **Options** changes them on a running cluster, replacing every node one at a time.
- The management Health page, the create wizard, the pre-flight and `NodesSkipped` name an unreachable node with its status and reason ([Troubleshooting](troubleshooting.md#a-node-is-online-but-not-reachable)).
- A workload cluster's Health page lists such a node as a warning with its fix, and the fleet and Health tab count it.
- Nodes take registry mirrors, trusted CAs and a proxy on every distribution and node OS, set in the wizard or on the cluster page, and a change replaces the nodes one at a time ([clusters.md](clusters.md#sites-with-limited-access)).
- `registryMirrors` lists up to 4 mirror addresses per registry, with an optional certificate authority, for Talos, kubeadm, RKE2 and k3s.
- `trustedCAs` puts PEM certificates into Talos's trusted roots or the node OS's trust store, and Kubehenge refuses private keys, expired certificates and text around them.
- `egressProxy` serves nodes as well as add-ons, takes an `httpsUrl` and lets the cluster's own networks and API address bypass it.
- The interface warns while the management cluster's etcd backups are off, again each week. An administrator can dismiss it for 30 days.
- **Export** and `kubehenge appliance export` save the appliance's state, encrypted. **Restore from an export** and `kubehenge appliance import` read it back.
- **Recreate…** and `kubehenge appliance etcd-backups recreate` make the management cluster's VMs again and restore a snapshot.
- A Cluster whose VMs are all gone shows **VMs missing**. VMs that no Cluster owns show as **Unowned VMs**.
- Each cluster's spec, with its credentials, keys and certificate authorities, is stored in the backup target on every change. It is sealed by a key the appliance export carries.
- The fleet warns until the appliance has been exported, as the stored cluster specs open only with this appliance's key.
- Backup settings and `etcd-backups set-up --spec-recipient` take extra age public keys to seal specs to. `create --from --identity` opens those Secrets offline.
- `kubehenge cluster export` and `create --from` say whether Secrets are included. A Secret that cannot be opened stops `create --from` unless `--without-secrets` is given.
- `kubehenge appliance ready-for-reboot` exits 0 only when every etcd member is healthy. With `--node NODE`, it exits 0 when stopping that node's guests leaves every cluster's etcd a healthy majority.
- A blocked reboot prints its first blocker in one line, with the cluster, the member and the node.
- **Administration**, **Health** shows the same answer for each Proxmox VE node under **Ready for reboot**.
- The install guide patches Proxmox VE hosts one at a time, rebooting each once the check passes for it ([install.md](install.md)).
- A cluster whose API is silent for 10 minutes, with under a majority of control-plane VMs running, gets `ControlPlaneQuorumLost`. An event of that name and a Health item come with it.
- **Recover…** also works on a cluster that lost quorum, through the interface, the CLI and kubectl. It lists the control planes still running and warns that what only the lost members held is gone.
- The troubleshooting page covers recovering a cluster that lost two of three control planes, with the kubectl annotation.
- A release mirror serves the RKE2 and k3s releases in place of GitHub ([clusters.md](clusters.md#mirroring-the-releases)). Nodes, the interface and `kubehenge release pin --mirror` read from it.
- An RKE2 or k3s cluster can name its own mirror in `releaseMirror`, in the wizard or Options ([clusters.md](clusters.md#a-clusters-own-release-mirror)). It replaces the management cluster's for its nodes.
- A node whose release download fails names the file and the mirror or GitHub.
- While Proxmox VE nodes run different major versions, new VMs go to the oldest version's nodes with room, so a drain or HA move back works. Otherwise they go to newer nodes, with a Warning event.
- The Health page lists the nodes of each Proxmox VE version, as "Proxmox VE 8 and 9 nodes in one cluster". The cluster carries them in the annotation `kubehenge.dev/proxmox-versions`.
- The Health page lists a cluster whose VMs have different interface MTUs on different nodes. The network's `mtu` setting gives every VM the same size ([clusters.md](clusters.md#interface-mtu-and-queues)).
- [install.md](install.md) has an "Upgrading Proxmox VE" section.
- Clusters can run RKE2 and k3s v1.37.2, v1.36.6, v1.35.10 and v1.34.13.

### Changed

- The installer checks `--bridge` before it downloads anything, and takes a bridge, Open vSwitch bridge or SDN VNet. Without it, the installer uses the bridge of the node's default route, else `vmbr0`.
- `--ip` and `--gateway` take IPv4 only and are checked at once.
- The installer ranks storages: local block storage, then directories, NFS, CIFS and CephFS, each by free space. It leaves out storages with under 9 GiB free.
- The installer stops when the cluster has an appliance already. `--upgrade` and `--certificate` on the wrong node name the node that runs the container.
- The installer stops early and says why, without quorum, with only loopback name servers or with too little room for downloads. A failed download gives curl's exit code and the HTTP status.
- An option without its value reports `<option> needs a value`. A storage name is matched as written, and a `--ctid` another guest has is refused.
- A container that cannot resolve the API's name makes the installer try the other names and addresses the certificate covers. When none works, it names each one it tried.
- A refused or timed-out connection to the Proxmox VE API is reported as a failed connection, not an untrusted certificate.
- A VLAN tag on a VNet of a VLAN zone is refused.
- New management VMs get their MAC addresses from Proxmox VE, so two installs on one network never share them.
- A failed management cluster run's error carries OpenTofu's diagnostics, not only its exit status.
- Changing the management cluster's Proxmox VE nodes once it is Ready is refused, as its VMs would migrate.
- An answer from Proxmox VE larger than 1 MiB fails with an error naming the path.
- The pre-flight takes too little free space as an error on thick LVM and ZFS without sparse, and as a warning elsewhere.
- Deleting a machine's VM also removes it from HA resources, backup jobs and replication jobs, and drops disks left under its ID.
- A VM with Proxmox VE's protection flag is not destroyed, and the stalled deletion names the flag and `qm set <vmid> --protection 0`.
- A refusal from Proxmox VE reads "Proxmox VE refused:" with its own reason, such as "VM is locked (backup)". Only a lost connection, a timeout or a gateway error reads "did not answer".
- A refused second factor says it may be locked. A refused recovery key says the Proxmox VE cluster may lack quorum.
- The docs' example roles for cluster users hold `Pool.Audit`. A user without it is told so on the cluster page and on reboot, instead of "The machine has no VM in the cluster's pool".
- A Proxmox VE backup of every VM leaves cluster nodes out (`backup=0`) and never freezes them, as etcd snapshots and Velero cover them. Etcd snapshots use the backups' target and the browser's time zone.
- Prometheus reads every ServiceMonitor, PodMonitor, Probe, ScrapeConfig and PrometheusRule of the cluster, not only the release's.
- Monitoring installs and upgrades bring the Prometheus Operator's CRDs up to date.
- Kubehenge no longer installs cert-manager, Kyverno or monitoring over a cluster's own install.
- An appliance with a state older than the management cluster's, as after a snapshot rollback, cannot apply or remove it. Administrators take over from Administration or `kubehenge appliance take-over`.
- Switching automatic upgrades on names the cause when it fails.
- An appliance upgrade no longer fails when a proxy or mirror drops a download or answers 502, 503, 504 or 429. A slow link fails it only after two minutes without data.
- A node image refresh or hold starts as soon as the cluster's `upgrades` change, the cluster settles or its class gets a new build, not up to five minutes later.
- A template build that makes no progress for 10 minutes fails and is tried again, where it held the run for 45 minutes.
- The add-on room check counts the memory the add-ons' pods request, not only what they use, so their pods no longer stay pending.
- When Proxmox VE's download server drops the pinned container template, the installer takes the Debian 13 one from the signed template index and checks its signature.
- A failed management cluster run lists the pods it waited for and why, such as a node without the memory for one.
- Proxmox VE HA never moves cluster nodes to a host whose CPU is too old for the node OS, such as Rocky Linux 10 without x86-64-v3.
- A Talos upgrade first waits for the StatefulSets with a ready pod on the node, then drains for its drain timeout (60 minutes by default), not a fixed five minutes.
- Clusters do not move to a build whose kernel is older than the previous build's, and **Templates** marks it. The controller builds again an hour later, 3 times at most.
- The management cluster's VMs take random VM IDs from the upper half of Proxmox VE's `next-id` range (Datacenter, Options), else from 10000 to 99998. The setup stops when none is free.
- Clusters run only on the nodes that can clone their template, as one on unshared storage clones only on its own node. With none allowed, the refusal names the template, its storage and the fix.
- `kubehenge template create` and the build dialog say when the template's storage is not shared. Without `--storage`, the command takes the shared storage with the most room, else asks.
- Placement leaves out nodes where the cluster's storage is unavailable, and needs one online node that has it.
- A template build checks its storages' content types and its own `Datastore.AllocateSpace` before downloading. Without `--iso-storage` it takes the first ISO storage the token can write to.
- Template builds and new clusters check the datacenter's `user-tag-access` and `registered-tags` first, as Proxmox VE does. Tags match with their case, and only `Sys.Modify` on `/` bypasses the options.
- Applying a Cluster waits at most 2 seconds for Proxmox VE. When it is slower, the storage and template checks run as the cluster is created.
- The create wizard asks Proxmox VE for the user's privileges once, so 20 nodes and 30 VNets take 31 calls at most, not 600.
- New VMs avoid a Proxmox VE node in HA maintenance. With no node left, the refusal names why.
- The interface's certificate is valid from an hour before it is issued, so a browser whose clock runs behind accepts it.
- A cluster's bridge or VNet must exist on a node it may use, or the cluster is refused. Placement leaves out the nodes without it.
- The default StorageClass sets `discard` and `ssd`, so thin storage takes back the space of deleted data. The controller recreates a cluster's existing class once to apply it.
- The setup log names the missing `VM.GuestAgent.Audit` when Proxmox VE refuses the management VMs' addresses, then carries on.
- Placement, template builds and volume owners skip a Proxmox VE node the cluster cannot reach, such as one answering HTTP 596 or taking over 10 seconds.
- The management VMs get `startup: order=1,up=90`, so they start first after a host boots.
- The controller refuses an etcd reset to one machine unless the roll stalled or the quorum is lost, for kubectl and GitOps too. The restore status gives the reason.
- The installer is a full-screen guide on a terminal (`kubehenge install`, started by `install.sh`). It asks DHCP or static, then only what is ambiguous, and shows a summary before it changes anything.
- A container that gets no DHCP address names `--vlan` and the DHCP server, and the guide offers a static address and retries. A static address that already answers is refused before anything is created.
- The installer's steps show as a live list, and their commands' output goes to `/var/log/kubehenge-install.log`. An interrupt removes the half-made container, its disks and temporary files.
- `install.sh` only downloads and checks the release, then starts the guide. A run without a terminal names the missing `--ip` and `--gateway`.
- New Talos machines clone only baked templates. The template refresh deletes the ones made from the Image Factory once nothing waits on them.

### Fixed

- Cluster nodes start again when their Proxmox VE host reboots, as templates set `onboot` for their clones. Nodes from older templates get it once they are replaced from rebuilt ones.
- AlmaLinux and Rocky Linux template builds no longer fail in the hours after a kernel release, as the kernel's extra modules come with the kernel itself.
- Draining a node no longer waits on Kyverno's admission controllers, which run on different nodes.
- Changes, plans, worker deletions and etcd requests no longer fail with "the cluster changed meanwhile" while the cluster is busy. That message now means another user changed the cluster.
- A browser tab shown again after a while in the background no longer marks the fleet and health as stale before its first read answers.
- A cluster's VM that an administrator renamed is still destroyed with its machine.
- A VM of another name under a machine's VM ID, with no UUID to check, is no longer dropped silently. The machine stays, with a warning event and a condition naming the VM ID and the VM found.
- Privileges granted through a pool, or by an ACL without propagate, count as held. Storages, VNets and guests reached that way no longer show as out of reach.
- A sign-in name over 64 characters, realm included, is refused at once with the limit, not with an error that read like an outage.
- A user name with an `@` of its own, such as an Active Directory principal name, signs in with the chosen realm.
- Certificates from Sectigo, DigiCert, ZeroSSL, Google Trust Services and step-ca no longer fail with `externalAccountRequired`.
- Activity no longer misses a kubectl change that the interface first reads after the API server restarted or right after the management cluster's setup.
- An appliance whose certificate has expired upgrades again, where its health check rolled back every upgrade.
- After a restore, the Administration page says that automatic upgrades lost their key, and switching them off and on works again.
- `install.sh --upgrade --proxmox-url <URL>` moves the appliance to another address of the Proxmox VE API, checked as at install.
- An upgrade first checks for free space of about three times what is installed, so a full disk no longer leaves the old software half replaced.
- An upgrade cut off by a reboot or a kill is undone at the interface's next start, or when `install.sh --upgrade` runs again, where its status said "under way" for ever.
- After a restore to another ID or a clone, the backup check and the interface's commands still find the appliance. A guest ID that is gone no longer counts as backed up.
- The demo's health pages read each sample cluster's control plane without "no matches for kind" errors.
- A bucket with object lock no longer keeps two locked copies of each etcd snapshot, and pruning deletes all of a snapshot's objects.
- A management cluster run whose sign-in runs out keeps its state, so the next run no longer fails on pools it had made.
- Stopping the appliance during a management cluster run (migration, stop-mode backup, reboot) gives OpenTofu up to 150 seconds to save its state. The run then fails and says why.
- A VM renamed in Proxmox VE is renamed back within 15 seconds with a `VMRenamedBack` event, so Kubernetes no longer deletes its node as gone when it is next not ready.
- A worker moved to another Proxmox VE node gets its `topology.kubernetes.io/zone` label updated and its CSI plugin pod restarted, and new node-local volumes are created on the right host.
- A cluster storage outside the management cluster's `workload_datastores` is refused, naming the setting to add it to, where the clusters' tokens failed with a permission error.
- A Proxmox VE node that shows online but whose status cannot be read is left out of placement and counted in `NodesSkipped`, where it stopped every cluster from being placed.
- A cluster whose name matches a Proxmox VE pool holding other VMs is refused instead of taking the pool over.
- A machine still finds its VM when Proxmox VE lists the VM without a name, as when its node drops out of the statistics. One with no VM shows "Not reporting".
- Machines being deleted on a Proxmox VE node that left the cluster for good no longer stay in Deleting. Kubehenge lets go of them, and the Cluster gets the event `NodeGone`.
- An etcd restore goes on without control-plane VMs that no longer exist in Proxmox VE. With none left, it says to rebuild with `kubehenge cluster create --from <file>`.
- A tab whose session another tab replaced asks to retry a refused change. It returns to sign-in when the other tab signed in as someone else.
- OpenID sign-in works from any name the interface answers to, where the provider's return lost the state cookie.
- A template on a down Proxmox VE node no longer fails the Templates page, the template refresh or the create wizard's versions. The page names each such template.
- A Talos node boots after 5 minutes without time sync, where it waited for ever and was replaced again and again. The Health page says `clock not synced`.
- New machines are no longer refused with "cannot reserve … of memory" on an overcommitted host. Placement skips nodes without room for the largest machine, and sets `NodesLackMemory` when none has it.
- A removed machine waits at most 60 minutes for its node to drain and 10 for its volumes to detach, where a rollout could stall for ever. `kubehenge cluster timeouts` changes both.
- Deleting a cluster looks only at the storages it used, on the nodes where they are active, so offline nodes no longer block it. The stall message says what abandoning leaves behind.
- Deleting a namespace that holds a cluster no longer hangs for hours.
- A machine's VM is cloned once, also when the management cluster's API server is slow. No stopped second clone is left to keep a deletion from removing the pool.
- While Proxmox VE refuses HA rules until its HA groups are migrated, Kubehenge sets `HARulesPending` and tries again after 5 minutes. It writes none while nodes run different major versions.
- A kubeadm control plane is ready as soon as its first worker joins, not up to 10 minutes later. A cluster without workers no longer reports its control planes as not ready.
- Workers of a Calico or Cilium cluster need room for the pods the CNI runs once per cluster, as the interface and the controller both ask.
- The release archive carries the module's OpenTofu providers, so the appliance applies the management cluster without downloads, on a closed network too.
- A template build waits up to an hour for a publisher's checksums and their signature to match, rather than failing at once.
- After a k3s or RKE2 upgrade, a cluster keeps the admission policy of the distribution's Gateway API chart. Helm could delete it while upgrading the Traefik CRD chart.
- Nodes pull up to three images at once, so a pull stuck on a slow registry no longer holds the later ones, and kubeadm nodes cancel a stalled request after five minutes. Nodes roll to pick this up.
- Links in a release's notes on GitHub open the docs page on kubehenge.dev, not a missing page.
- Links on kubehenge.dev to a heading with an apostrophe, such as "Back up the management cluster's etcd", reach the heading.

### Security

- The health identity may read `/metrics`, webhook configurations and endpoint slices for the upgrade checks.
- The installer sets up Debian's daily security updates in the container, through its proxy, and `install.sh --upgrade` adds them to appliances that lack them.
- Release files that do not match their pins are refused before anything is installed.
- Cluster API's token holds the module's own roles, with only the privileges the provider's calls need ([architecture.md](architecture.md#what-cluster-apis-token-may-do)). It loses `VM.Migrate`, `VM.Snapshot` and others that Proxmox VE's roles granted.
- Talos templates are baked on your Proxmox VE host from Sidero's images, each pinned by digest. They are no longer imported from the Image Factory without a checksum.
- Only pinned Talos releases are offered and admitted for a new cluster or a change of release.

## [0.4.2] - 2026-11-05

### Highlights

- New clusters' workers get 6 GiB, room for most add-ons.
- The installer lets you pick its storages and skips disabled ones.
- Activity shows every kubectl change, also across an API server restart.

### Changed

- The management cluster's nodes default to a CPU weight of 200 (`node_cpu_units`), twice a default VM's, down from 1000. A change reaches running nodes without a reboot.
- A new cluster's workers get 6144 MiB by default, up from 4096 MiB. That fits every add-on but Rancher, logs, backups and GitOps.
- Where several storages fit, the installer asks which takes the appliance's disks and which the template (`--storage`, `--template-storage`). It never uses a disabled storage, such as `local` on some nodes.
- The installer downloads the container template itself and checks its SHA-512, without `pveam`. It uses a template already on a storage where it is.
- The installer sends only its downloads through the datacenter's HTTP proxy, no longer its calls to the Proxmox VE API.
- Installs, template builds and management cluster runs no longer fail when GitHub release downloads fail for a few minutes.
- Stop or pause a workload before its volume snapshot, as the snapshot copies a volume its pods may still write to ([clusters.md](clusters.md#volume-snapshots)).

### Fixed

- Activity no longer misses a kubectl change made just before an API server's log rotates or the API server restarts.
- A Talos upgrade no longer fails when the registry drops the connection while a node pulls its installer.

### Security

- The installer prints the datacenter's proxy without its credentials.

## [0.4.1] - 2026-11-05

### Before you upgrade

- The Pod Security Admission default is `baseline`, not `privileged`. Clusters that never set `podSecurity.admission` get new control planes, so set `privileged` first where pods need it.
- Velero backups and RKE2's or k3s's own etcd uploads stop until each cluster has its own backup access key. Store one for each cluster ([clusters.md](clusters.md#back-up-and-restore)).
- Remove `cluster_volume_snapshots` from the management-cluster module's variables, as the setting is gone.
- The management-cluster module needs the Proxmox VE provider 0.120, so run `tofu init -upgrade`.
- OpenID sign-in needs `kubehenge serve --public-url`. The appliance sets it, so only an interface run by hand needs a change.
- Only `kubehenge template`, `controller`, `serve` and `csi-proxy` take `--proxmox-url`, `--proxmox-ca` and `--proxmox-insecure`. Remove those flags from scripts that pass them to other commands.
- The API server refuses Clusters that break the interface's rules (listed under Changed), so check the Clusters kept in Git first.
- Fixed pools need one node address more than their machines.
- The memory check reserves 3376 MiB for a kubeadm control plane's own use, up from 2392 MiB.
- Kubeadm and Talos workers reserve 200 millicores for CoreDNS, so a single one-core worker holds fewer add-ons ([clusters.md](clusters.md#machines)).
- A control plane with add-ons counts up to 1808 MiB more memory when its cluster runs a CNI other than the class's default ([clusters.md](clusters.md#machines)).
- Changes to a cluster already short of memory go through only when they leave it no shorter.
- Boot logs need the kubeadm, RKE2 and k3s templates built again.
- Upgrade with `install.sh --upgrade`, which adds the volume where automatic upgrades of the management cluster keep their sealed secrets.
- Applying the management cluster replaces Talos nodes, for a new log target. It replaces kubeadm, RKE2 and k3s control planes too, for a kube-vip CPU request and more ([upgrading.md](upgrading.md#when-a-release-changes-a-clusterclass)).
- Upgrade from 0.3.1 straight to 0.4.1, as 0.4.0 was never published.

### Highlights

- Activity shows who changed what, kubectl changes included.
- Notifications by webhook, ntfy or email when a cluster needs you.
- Drive clusters from scripts and CI with `kubehenge cluster` and an API token.
- Stuck clusters say what holds them and how to recover.
- The management cluster's etcd is backed up on a schedule, encrypted.

### Added

- `kubehenge serve --demo` serves the interface over seven sample clusters, marked **Demo**, and refuses every change.
- **Activity** lists who did what, newest first, in Administration and on each cluster's page. It includes the management cluster's events of the last day, and `kubehenge appliance activity` lists it too.
- The setting **kubectl changes** (`api_audit_log`) adds the changes people make with kubectl, from the audit log.
- **Machines** lists the control plane and the worker pools with their sizes. It adds, resizes and deletes pools and resizes the control plane, staged with the other changes.
- **Delete** on a worker drains it and shrinks its pool by one.
- **Cordon** and **Uncordon** act on a node through an identity that may change only its cordon.
- **Reboot** restarts a machine's VM, with `VM.PowerMgmt`. **Console** opens its console in Proxmox VE, with `VM.Console`.
- The theme can be set to light, dark or the system's.
- **Copy as YAML** on the create wizard's check step copies the cluster for kubectl or a Git repository.
- Each identity provider has its own sign-in button.
- A finished backup's or restore's run page shows the end of its Velero log.
- **Notifications** go to a webhook, an ntfy topic or email ([install-settings.md](install-settings.md#notifications)). They report a cluster problem lasting 5 minutes and its end, a failed run and management cluster problems.
- **Administration, Notifications** sets the targets and sends a test, as `kubehenge appliance notifications` does in the shell.
- A cluster with the monitoring add-on lists its firing alerts on its Health page.
- `kubehenge cluster` lists, creates, scales and deletes clusters, prints a kubeconfig and acts on machines through the interface.
- The interface takes a Proxmox VE API token from `KUBEHENGE_PROXMOX_TOKEN` or an `Authorization: PVEAPIToken=…` header, with the token's privileges. Scripts and CI need no password ([From the command line](clusters.md#from-the-command-line)).
- `KubehengeReady` and `MachinesStalled` say what holds a Cluster up, in kubectl as in the interface. A held-up cluster shows so above its views and counts among those that need you.
- `KubehengeReady` carries the error Kubehenge's controller last met there, with a Warning event for each.
- `MachinesStalled` says when a machine is not ready and none has become ready for 20 minutes, with the worst its Machines and ProxmoxMachines report.
- A change or creation whose machines are stuck shows under **Stalled** in the runs.
- The controller counts settled and stalled rollouts in `kubehenge_machine_rollouts_total` and times them in `kubehenge_machine_rollout_duration_seconds`.
- Every answer of the interface carries a request ID, shown as an error's reference and on every journal line of the request.
- The appliance answers `ok` at `/healthz` without a sign-in.
- The interface and the controller take `--log-level` and `--log-development`, set by `KUBEHENGE_LOG_LEVEL` on the appliance and `controllerLogs` in the chart.
- The controller serves its metrics over HTTPS to accounts holding `kubehenge-metrics-reader`. They include how often Kubehenge's Cluster API hooks held a cluster back or refused it ([troubleshooting.md](troubleshooting.md#where-to-look)).
- `kubehenge diagnose <namespace>/<cluster>` and **Support bundle** on the cluster's page write one `.tar.gz`. **Support bundle** is there for those who may download the cluster's kubeconfig.
- The bundle holds the Cluster and every Cluster API object of it, their events, its machines' boot logs and the log lines that name them.
- Its log lines come from the controller, capmox, the Add-on Provider for Helm and the interface. It holds no Secret, and tokens and passwords become `[REDACTED]`.
- **Boot log** in the Machines view, or `kubehenge.dev/boot-log-request`, saves a node's boot log in the ConfigMap `<cluster>-boot-logs` ([troubleshooting.md](troubleshooting.md#a-nodes-boot-log)).
- Boot logs are on by default and give the controller `VM.GuestAgent.FileRead`. `node_boot_logs = false`, or **Nodes' boot logs** in the setup, switches them off ([install-settings.md](install-settings.md#nodes-boot-logs)).
- A backup can be deleted before it expires, once its name is typed.
- A restore can pick its namespaces, its kinds of resources and whether the volumes' data comes back. A finished restore lists Velero's errors and warnings by namespace.
- A cluster can read the backups of others in its namespace on the same target (`backups.readFrom`), to restore them. One created to read another's also restores that cluster's volume data.
- The health page and the fleet say when the last backup failed or backups are overdue ([Back up and restore](clusters.md#back-up-and-restore)).
- The plan and kubectl warn of a change that replaces a cluster's only control plane.
- A control-plane machine not ready for 20 minutes sets `ControlPlaneRollStalled` (`watch.stall_minutes` in the module, `watch.stallMinutes` in the chart), with why and whether the API answers.
- A stalled roll also gets a warning event, an item on the Health page and **Recover…** on the cluster's page.
- Recover, or `kubehenge.dev/etcd-restore` naming a `machine`, keeps that control-plane machine and replaces the others. It resets etcd to that machine's database when the API is down ([troubleshooting.md](troubleshooting.md#one-control-plane-its-roll-stalled)).
- While a cluster is being deleted, its page and `kubehenge.dev/deletion-status` list every object holding the deletion and why.
- A deletion that waited 20 minutes sets `DeletionStalled` with a warning event, listed in the fleet and on the Health page.
- **Abandon…**, or `kubehenge.dev/abandon-deletion` set to the cluster's name, deletes the rest without draining machines. It ends once no ProxmoxMachine or ProxmoxCluster is left, or after 5 minutes.
- Each thing left behind in Proxmox VE is named in a `LeftBehind` event ([troubleshooting.md](troubleshooting.md#a-cluster-does-not-finish-deleting)).
- kubeadm's control plane is replaced 60 days before its certificates run out.
- RKE2 and k3s workers, k3s's control plane and an RKE2 control plane of three or more roll from 60 days before expiry, one machine at a time. A smaller RKE2 control plane says to restart `rke2-server`.
- The Cluster gets `CertificatesExpiring` with events, on its Health page and in the fleet, until a minute after the last replacement.
- The kubeconfig and talosconfig kept for each cluster are watched too ([troubleshooting.md](troubleshooting.md#certificates)).
- The interface warns administrators 30 days before the management cluster's admin credentials run out, and an apply renews them.
- A failed template build is tried again, from the interface, `kubehenge template create` and the weekly build, unless the failure would repeat, such as a node whose CPU is too old.
- A weekly build that still fails records `TemplateBuildFailed` on the ConfigMap `kubehenge-template-refresh` ([troubleshooting.md](troubleshooting.md#template-build-fails)).
- The Health page and the fleet show problems with a cluster's VMs and storage, checked every 15 seconds.
- A VM stopped, paused by hand, paused by QEMU after a disk error, or crashed for 3 minutes sets `VMsNotRunning`.
- A storage 85% full on a node the cluster runs on sets `StorageNearlyFull`, an error from 95%. Both conditions record events ([troubleshooting.md](troubleshooting.md#vms-that-do-not-run-storage-nearly-full)).
- A held Kubernetes upgrade sets `UpgradeHeld`, with the reason `RancherKubernetes`, `RancherElsewhere` or `TalosUpgrade`.
- The fleet and the Health page show **Upgrade held for Rancher** or **Upgrade waits for Talos**. `kubehenge cluster list` shows the reason in STATUS ([troubleshooting.md](troubleshooting.md#upgrades-held-back)).
- **Administration, Backups** snapshots the management cluster's etcd on a schedule into a backup target, encrypted, and lists the snapshots there.
- **Restore…** wipes etcd on the control-plane nodes and restores one with the state passphrase, also while the API is down ([install-settings.md](install-settings.md#back-up-the-management-clusters-etcd)).
- An appliance upgrade is rolled back unless the new interface answers within 2 minutes and stays up for 20 seconds.
- The Administration page shows such an upgrade as rolled back, with why ([troubleshooting.md](troubleshooting.md#appliance-upgrades)). `install.sh --upgrade` checks and rolls back the same way.
- `kubehenge appliance` in the appliance's shell shows the upgrades and how the last went, asks for one and checks the interface.
- `kubehenge appliance` sets up, lists, takes and restores the management cluster's etcd backups, with the Administration page's privileges and refusals ([upgrading.md](upgrading.md#from-the-appliances-shell)).

### Changed

- A change to a cluster or machine shows at once in the fleet, the runs and the cluster's page.
- The fleet list at `/clusters` takes the whole page and can be filtered, grouped and sorted. With no clusters yet, it shows whether a VM template is built and whether you may create clusters.
- Each cluster has one health verdict, the same wherever it shows.
- A cluster's page opens at once with what the fleet list last read. A cluster just created or deleted shows so in the list and the rail at once.
- A view seen before shows its last reading while it reads it again, and a first read shows a placeholder in its shape.
- A tab with something to look at carries a badge, and a strip above the cluster's views shows the worst problem.
- A reading that could not be renewed is greyed out as stale. While the clusters cannot be read, the list counts down to its next try.
- A failed run starts again from its page with what it was started with, and asks again for a passphrase or typed name.
- An etcd snapshot, an etcd restore and a change show their events since they began.
- Machines on an offline Proxmox VE node show as down, and those whose kubelet stopped reporting as not reporting. Nodes of a cluster that does not answer show as not read.
- The top bar and fleet list fit phones, where fields stack.
- A cluster's options are grouped, with on-or-off settings switched in their rows.
- **Scale** sends only what changed.
- **Upgrade** offers the newest version it may move to and checks it first.
- A machine is replaced from its row.
- The create wizard starts from the newest working cluster's settings, or from another's or the defaults. It takes the network from the bridge, suggests free addresses and marks typed ones in use.
- The wizard shows each add-on as a card with its memory. **Confirm** has the API server check the cluster and weigh its memory and disk against what is free.
- The management cluster is set up in steps from what the nodes report, with its health shown and its removal in a danger zone.
- A read that hangs is given up after 30 seconds.
- What needs attention leads to where it is acted on, the machine's row in **Machines** or **Backups**.
- A failed run of the appliance links to the page it is started from.
- The API server refuses a new pool whose name cannot be part of its nodes' host names.
- A mistyped `kubehenge` subcommand fails and names the closest one. A command given the wrong arguments says which it takes, such as `give the cluster's name`.
- `kubehenge cluster list -o` checks its format before it calls the interface, and `kubehenge cluster list` and `create` refuse `-n`.
- `kubehenge appliance` takes `--json`, `--user`, `--password-file` and `--totp` after its subcommand.
- A Proxmox VE task that fails is reported with its UPID and the last lines of its log, not its exit status alone.
- The interface's account in the management cluster may read every Cluster API object in its namespaces and the logs of the controller, capmox and the Add-on Provider for Helm.
- Volume snapshots need no `root@pam` password or `Permissions.Modify` on `/`. Every cluster on storage local to each node may take them, with `VM.Clone` on its pool.
- Each cluster's volume snapshots are copied with its own token, one at a time, into a VM in its pool on the volume's node.
- A snapshot of a large volume turns ready once its copy is whole.
- A Cluster applied with kubectl or GitOps is held to the interface's rules by the API server ([clusters.md](clusters.md)).
- Those rules are a name of at most 40 characters, a version in the distribution's form and 1, 3, 5 or 7 control-plane nodes.
- The rules allow upgrades of one minor version at most and never back, and at most 100 workers in each pool.
- Node addresses and the control-plane endpoint must be on the gateway's network, with the endpoint outside the node addresses.
- The controller gives a new cluster, from kubectl or GitOps too, the pod and service ranges it does not name. A cluster gets its distribution's own ranges where they are clear of the nodes' network.
- A cluster that runs Cilium gets ranges clear of every other cluster's.
- The API server refuses pod or service ranges that overlap the nodes' network or each other, or are not IPv4.
- The management cluster keeps answering on a busy host, with a CPU weight of 1000 for its nodes (`node_cpu_units`).
- Cluster API's providers allow 5 s for each health probe and six missed liveness probes, so a busy management cluster no longer restarts them.
- The Add-on Provider for Helm keeps each pinned chart once downloaded, so it no longer takes over 100 MiB reading a large repository's index.
- Every add-on's pods request CPU and memory, as do RKE2's and k3s's Traefik, CNI and snapshot controller and kube-vip. Busy nodes no longer restart them on failed liveness probes.
- The add-ons' CPU figures count the new requests, so a 2-core worker no longer takes every add-on on RKE2 and Talos.
- kubeadm and k3s clusters with Calico no longer run Goldmane and Whisker, Calico's flow-log aggregator and viewer. That saves CPU on small nodes.
- capmox, which creates the clusters' VMs, moves to its v0.9.2 release.
- A new kubeadm cluster's control planes get 4800 MiB by default, up from 4096 MiB, as a cluster with Calico needs.
- **Ctrl K** starts a cluster's actions too. Each action also opens from its own address.
- Shortcuts that leave a page take two keys in turn, such as `G` `C` for the clusters, so a stray key does nothing.

### Fixed

- Activity no longer misses kubectl changes behind a long stretch of other requests in the API server's log. It warns when lines rotated away before it read them.
- An etcd restore or reset of a CIS-hardened RKE2 cluster takes about 2 minutes, not 17.
- Applying the management-cluster module no longer finishes while core Cluster API is still being reinstalled after its upgrade.
- A template build or a cluster's storage set-up no longer fails when Proxmox VE kills a VM create before it starts. It goes on under the next VM ID and logs how to remove the VM left locked.
- A template build no longer fails on one dropped connection or 5xx answer from the publisher of a checksum, signature, key or Talos schematic.
- Deleting a template build checks that its VM ID still holds that template, as Proxmox VE reuses freed IDs.
- An add-on whose publisher moves a version's tag to a new build, as the Proxmox CSI plugin's did, still installs and upgrades.
- Rancher installs the Turtles, webhook and Fleet charts Kubehenge names, from the chart repository in its pinned image.
- A k3s or RKE2 upgrade with an older Gateway API chart installs it. Kubehenge's admission policy guards only the CRDs it installs, on kubeadm and Talos.
- Kyverno's controllers hold their leader leases through a stall of up to 50 seconds, like the other add-ons, not 10.
- Kyverno's admission controller runs two replicas with a disruption budget, so an etcd pause no longer refuses every pod. Its add-on figures rise to 640 MiB and 500 millicores.
- A kubeadm control plane with Calico and every add-on no longer stalls its API server. Its memory counts as measured use plus 25%, 4976 MiB with every add-on but Rancher.
- Applying the management-cluster module no longer ties up a Proxmox VE API worker. The Talos image downloads without waiting for the module's other changes.
- Kubehenge's admission checks the variables of every cluster, the first of each distribution included. A later change of its CNI or CIS hardening no longer escapes the rules.
- When the installer removes a container whose interface failed to start or reach the API, it prints the interface's log first.
- The installer's check of the new appliance verifies its certificate instead of skipping it, and `install.sh --help` lists every option.
- `kubehenge template create` and `template refresh` refuse an empty `--node` before calling Proxmox VE.
- The controller refuses a Pod Security exemption list with anything after its closing brace, where it silently held the namespaces after it to the cluster's level.
- The next template refresh no longer waits for the last one's Lease to run out.
- After an etcd restore, a Talos cluster's nodes reach the API server and every other Service. The by-hand steps do the same with `etcdutl`.
- After an RKE2 or k3s etcd restore, clients watching from before no longer miss changes. The by-hand steps do the same with `etcdutl` and `openssl`.
- Talos clusters with Cilium send their services' and kernel's logs to Loki.
- When the interface stops, as on an appliance upgrade, it lets requests under way finish and stops Headlamp and token upkeep first.
- RKE2 clusters with Cilium start on AlmaLinux and Rocky Linux nodes, where SELinux kept Cilium from installing its portmap plugin.
- k3s and kubeadm clusters with Calico start, where Calico's node agent failed on the nodes' read-only `/usr`.
- A kubeadm cluster with Calico, applied with kubectl, gets a pod range and so runs Calico.
- Rolling a Calico cluster's nodes no longer stalls, with RKE2's own Calico too.
- Host ports, Traefik's among them, work on RKE2 and kubeadm clusters with Calico or Canal on AlmaLinux, Rocky Linux and openSUSE Leap.
- Calico no longer reports itself degraded on the AlmaLinux, Rocky Linux and openSUSE Leap templates.
- The kubelet's pressure metrics work on AlmaLinux and Rocky Linux nodes.
- A fixed pool's rollout no longer waits for ever for a spare node address.
- Two clusters on the same bridge and VLAN can no longer be given the same node addresses or control-plane endpoint.
- With `proxmox_insecure`, etcd restores through the guest agent skip the check of Proxmox VE's certificate too.
- A scale-down during a Talos upgrade no longer holds the cluster's other Talos upgrades until **Try again**.
- A Talos install that stalls for three minutes or loses the node is tried again.
- An etcd restore that succeeded is no longer recorded as failed with "the controller restarted during the restore".
- Removing a management cluster node no longer destroys another VM that took its ID, such as a template being built. Its VMs get random IDs from 10000 to 99998.
- A machine whose clone fails is cloned again under a new VM ID. It no longer waits for ever on another VM that took the old ID and deletes it with itself.
- Deleting a machine destroys the VM under its ID only once the VM's name and SMBIOS UUID confirm it, so capmox no longer destroys the next clone given a freed ID.
- Deleting a machine finishes once its VM ID is free or held by another VM or a container.
- An AlmaLinux or Rocky Linux template build moves to the next mirror when one serves a broken `repomd.xml`, where its retries read the same broken file.
- k3s clusters run without k3s's local path provisioner, whose StorageClass also claimed to be the default, so a claim without a class no longer ends up on one node's disk.

### Security

- Deleting a cluster or restoring its etcd takes the cluster's name in the request, as the dialogs already ask for it.
- A change made against a cluster someone else has changed since is refused (412) instead of undoing theirs. The page drops what was staged and shows the cluster as it is.
- The interface's credential in the management cluster is a token that runs out after 30 days and is renewed daily. It replaces one that never expired.
- Too many failed sign-ins refuse further tries for a while, by that user from that address and from that address overall. Failures from elsewhere cannot lock an administrator out.
- Headlamp's port takes changes and WebSockets only from its own pages, and both ports send `Strict-Transport-Security`.
- A certificate the installer renews keeps only DNS names the cluster's CA signed or this node's DNS resolves to the appliance.
- The installer takes a static address from the container's configuration rather than from inside it.
- The updater keeps one capability, runs under a system-call filter with memory that cannot be made executable and hides other users' processes. The interface runs under the same filter.
- The state passphrase and token that automatic management upgrades keep are sealed, with the key on a 1 GiB volume backups leave out.
- An appliance restored from a backup asks for automatic upgrades to be switched off and on again.
- Appliances read the release index from `https://kubehenge.dev/releases/index.json`, signed again every week from the latest release.
- Appliances refuse an index signed more than two weeks ago, or one that carries no expiry.
- The release key can be rotated ([releasing.md](releasing.md#rotating-the-release-key)).
- Pod Security Admission warns about and audits pods short of `restricted` at every level. Choosing `privileged` in the interface writes it into the cluster's variables.
- Kyverno exempts only the namespaces of the add-ons and the CNI a cluster runs, RKE2's own Calico among them.
- The controller's Runtime Extension hooks read the Cluster from the API server, not from the request. The delete hook acts only on a Cluster being deleted.
- The validating webhook fails closed, and the controller may not write ServiceAccount token Secrets.
- An etcd restore first takes a snapshot of etcd as it is and shows it on the restore. It refuses a snapshot without a well-formed SHA-256.
- The management-cluster module installs the Cluster API Operator from a chart archive checked against its SHA-256.
- The controller no longer holds the tokens that `proxmox_ha` and `etcd_restore` give it. Each sits in a Secret of its own (`kubehenge-proxmox-ha`, `kubehenge-proxmox-restore`, key `token`).
- Only a short-lived Job mounts each token, one per HA write or restore step ([architecture.md](architecture.md#tokens-kept-out-of-the-controller)).
- The HA Job writes and replaces only HA resources and rules that carry Kubehenge's comment. HA reads use the controller's own token.
- kube-network-policies enforces network policies in the management cluster, beside Talos's flannel.
- Nothing reaches a pod in `kubehenge-system` or `kubehenge-autoscaler` but the controller's webhook, lifecycle hooks and metrics.
- The HA and restore Jobs reach only DNS and Proxmox VE's API ([architecture.md](architecture.md#management-cluster)).
- Each cluster gets a backup key of its own, which stays in the management cluster for Kubehenge's own etcd snapshots only. A shared key let one cluster's admins delete the others' backups.
- The management cluster's etcd snapshots use a talosconfig that may only take etcd snapshots.

## [0.3.1] - 2026-10-28

### Highlights

- New machines start reliably.

### Changed

- The installer names the address of a download that fails, where curl gives only the HTTP status.

### Fixed

- A machine whose VM needs no configuration change is started instead of being reported ready while its VM stays off.
- A passing error while attaching the bootstrap ISO no longer fails the machine for good.

## [0.3.0] - 2026-10-27

### Before you upgrade

- Build the AlmaLinux 10 or Rocky Linux 10 templates first. Clusters move off Ubuntu onto them as the ClusterClasses change.
- Every cluster's control planes are replaced, for the API server's memory limit, and RKE2 and k3s control planes also for the etcd member fix.

### Highlights

- Talos clusters, beside kubeadm, RKE2 and k3s.
- AlmaLinux 10 and Rocky Linux 10 nodes in place of Ubuntu.
- Backups, GitOps, certificates and autoscaling for each cluster.
- See what a change replaces before it applies.
- Node templates stay current by themselves.

### Added

- The fleet runs down the left of every page, grouped into clusters that need you, those with work running and the healthy, each with its reason.
- The work under way runs down the right, snapshots, backups, restores, template builds and appliance upgrades included, and a failed run shows its first error.
- A cluster's views are tabs under its name, and its summary opens on its machines laid out by Proxmox VE node.
- A cluster's changes are staged, checked by the API server and applied together after a plan of what each replaces ([clusters.md](clusters.md#staged-changes)).
- Every run has a page, with its first error pinned above its steps and a count of the machines replaced.
- Administration has four pages, the management cluster, the appliance, templates and certificates.
- **Go to or run…** (`Ctrl K`) finds any cluster, view or action by a few letters, and single keys do the rest ([clusters.md](clusters.md#finding-your-way)).
- The interface follows the system's dark or light mode.
- Talos Linux has a ClusterClass (`kubehenge-talos`) with the other classes' variables, add-ons and checks but no `nodeOS`, and one extra variable, `talosVersion`, the release the nodes run.
- Talos control planes hold their address with Talos's own virtual IP, and the CNI is Talos's flannel unless the cluster chooses Cilium or Calico.
- Talos templates come from the Talos Image Factory, one per release, built on the Administration page, from the create wizard or with `kubehenge template create talos --talos-version`.
- Changing `talosVersion` upgrades the nodes in place through the Talos API, one at a time, control planes first, each drained first and one minor version per step.
- An upgrade that fails or rolls back stops the rest until **Try again** on the cluster's page.
- With node image updates on, Talos nodes move to new patch releases inside the maintenance window.
- The cluster page shows the Talos release, the upgrade under way and the last one, and downloads the talosconfig for those who may download the kubeconfig.
- Talos etcd snapshots are taken and restored through the Talos API, and a restore wipes etcd on every control plane, recovers it on the first and lets the others rejoin.
- Talos's service and kernel logs reach Loki through the node collector, under `job="talos"`.
- The template refresh keeps the two newest Talos releases' templates of each minor, and any a cluster still uses.
- Talos's controller manager and scheduler metrics are not scraped yet, as their certificates cannot be verified. Kubehenge scrapes them once Talos signs them with the cluster CA.
- Talos's bootstrap and control-plane providers are Kubehenge's forks, [cluster-api-bootstrap-provider-talos](https://github.com/kubehenge/cluster-api-bootstrap-provider-talos) and [cluster-api-control-plane-provider-talos](https://github.com/kubehenge/cluster-api-control-plane-provider-talos), on Cluster API's v1beta2 contract.
- The Talos controllers run only while a cluster uses Talos.
- Velero backs up to the S3 stores an administrator sets, on a schedule, keeping each backup as long as the cluster chooses, under a prefix of its own per cluster and without `kube-system`.
- The cluster page lists backups and restores and backs up at once. Those who may download its admin kubeconfig can restore the whole cluster or chosen namespaces.
- The management cluster rebuilds the node OS VM templates weekly with their updates, by default on Sunday at 01:00 UTC, set on the Administration page or with the module's `template_refresh`.
- The builds use an API token of their own that may build and delete templates in the template pool and nothing else.
- Each build is a template of its own, and the two newest of each template stay, with any a cluster still runs.
- A cluster's nodes move to a new build inside the maintenance window once it is a day old, one at a time, unless the cluster switches node image updates off.
- The cluster page shows which build the nodes run and when they next move.
- The Administration page shows the last run with its log and has **Build now**.
- Where the administrator allows it, cluster creators can have a missing template built from the create wizard.
- A new build keeps the CPU type of the template it replaces. With `--proxmox-insecure`, the builds reach the API without verifying its certificate.
- The cloud controller manager labels each cluster's nodes with their Proxmox VE HA groups or HA node-affinity rules.
- The cluster's token gets `Sys.Audit` on `/`, unpropagated, through a group the controller adds its user to. It only reads the configuration and ends the permission errors logged every few minutes.
- A cluster switches the labels off in the wizard, under **Options** or with its `ccm` variable. An administrator does so for all with **HA group labels** in the setup or the module's `cluster_sys_audit`.
- Administrators can allow extra cluster namespaces (**Namespaces for clusters**, `extra_cluster_namespaces`, `interface.extraNamespaces`), off by default. The wizard then asks for one ([clusters.md](clusters.md#more-namespaces-for-clusters)).
- A cluster's Headlamp can show workloads, ConfigMaps, events and logs, but no Secrets, to everyone without sign-in, through the `view` ClusterRole. Off by default, set with `headlamp.access: view`.
- A cluster on node-local storage (ZFS, LVM, LVM-thin, directory or btrfs) may take VolumeSnapshots, restore and clone them, with the class `proxmox` and, on kubeadm and k3s, a snapshot controller.
- Off by default. An administrator enables them with `cluster_volume_snapshots` (**Volume snapshots** in the setup, with `root@pam`'s password) and a cluster with `csi.volumeSnapshots`.
- That cluster's CSI plugin signs in as `root@pam`, as only it can copy volumes, so whoever takes over the cluster holds Proxmox VE. Switching it on takes `Permissions.Modify` on `/` ([clusters.md](clusters.md#volume-snapshots)).
- cert-manager issues certificates from Let's Encrypt or any ACME server, or from a CA of the cluster's own, constrained to its domain and downloadable from the interface.
- ACME certificates are proved by DNS-01 through Cloudflare, Route 53, DigitalOcean, Azure DNS, Google Cloud DNS, RFC 2136, ACME-DNS or Akamai, or by HTTP-01 through Traefik's Gateway.
- With DNS-01 or the CA, a wildcard certificate for the cluster's domain is Traefik's default and its Gateway's HTTPS listener's. The add-ons' Ingresses ask for their own where it does not cover them.
- The DNS provider's credential is typed into the interface per cluster, or once for every cluster that opts in with `Sys.Modify`. It can also stay in a Secret of the cluster's own.
- Argo CD or Flux, off by default, keeps the cluster in step with a directory of a Git repository, and leaves what it deployed running when switched off or to the other engine.
- A private repository is read with a deploy key Kubehenge makes and the interface shows, a stored token, or the owner's own Secret. Over SSH the server's host keys are read once and trusted.
- Argo CD signs in through the cluster's first identity provider with PKCE, its local admin disabled, and gives rights only to the groups named its admins.
- Flux is installed at a pinned version by the Flux Operator, whose web interface is an opt-in.
- Choosing the repository needs `Sys.Modify` on the pool, as the admin kubeconfig does.
- A worker pool can be autoscaled, at creation or later from the Scale dialog, with a minimum of 0 to 100 workers and a maximum up to 100.
- The autoscaler of the cluster's Kubernetes minor adds workers while pods wait and removes unneeded ones. It scales up from none by machine size with a 10% margin and node labels.
- The autoscaler runs in the management cluster with a token into its cluster and a request of 64 MiB. With `VM.Audit` on the workload pool, **Options** can run it on the cluster's control planes.
- An admission policy holds each autoscaler to its own cluster's pools and machines.
- Control planes stay tainted while a pool may grow, and add-ons need a pool that keeps a worker.
- The node addresses must hold every pool at its most. The Scale dialog warns when the Proxmox VE nodes lack the memory for it.
- A worker that finds no room shows `AutoscalerNoRoom`.
- Switching the autoscaler off fixes the pool at the workers it runs and removes everything the autoscaler was given.
- The controller takes etcd snapshots of each cluster on a schedule, or at once from the cluster page, into the backup S3 stores. The cluster chooses how many are kept.
- The cluster page lists snapshots, restores one, and downloads them for those with `Sys.Modify` on the cluster's pool.
- A restore stops every control plane, restores etcd on one and replaces the others. It goes through the Proxmox VE guest agent where an administrator switched that on, and as steps by hand where not.
- On RKE2 and k3s a cluster may opt into the distribution's own upload of its servers' snapshots to the same target. It is off by default and verifies the target's certificate.
- That upload puts the target's access key into a Secret in the cluster's `kube-system`, out of the bootstrap data, and stores its snapshots unencrypted for restoring by hand.
- An administrator can have the shared Headlamp sign in to each cluster as cluster-admin for holders of `Sys.Modify` on its pool. Off by default, set with the setup's Headlamp sign-in or `headlamp_sign_in`.
- The sign-in's token is made for the session, stays in the appliance and lasts an hour at most. The interface logs each token with its user and ID, and the cluster's audit log records the ID.
- Switching Headlamp sign-in off removes its accounts from every cluster, ending every token. Logging out of a cluster in Headlamp drops the session's token until the interface opens the cluster again.
- Every apply records the Kubehenge release that ran it, and once the appliance runs a newer release the Administration page says so.
- **Upgrade the management cluster** lists the components whose versions change and applies the settings with the state passphrase.
- The management cluster can follow the appliance's upgrades on its own, off by default, in their hour and once a day at most. A failed automatic run waits for the next day.
- Automatic management upgrades keep the state passphrase and a token of a Proxmox VE user with the Administrator role. Switching them off, or removing the management cluster, deletes both.
- An administrator can have the shared Headlamp offer the Helm app catalog and the Prometheus charts it ships with. Off by default, set in the setup or with `headlamp_actions`.
- Everyone who sees a cluster can list, install, upgrade, roll back and uninstall its Helm releases and chart its metrics from a Prometheus there, with their own credentials or the sign-in's.
- Charts come only from the appliance's Helm repositories, which only those who may set the appliance up add or remove, over HTTPS.

### Changed

- RKE2, k3s and kubeadm nodes run a node OS each cluster chooses with `nodeOS`, in the wizard or under **Options**. It is AlmaLinux 10 by default, or Rocky Linux 10 on `x86-64-v3` CPUs.
- Both run in image mode, a bootable container image of the family's own signed packages with a read-only `/usr`. openSUSE Leap 16.1 Immutable follows once openSUSE releases it.
- Each node OS holds only what a node needs, cloud-init, the QEMU guest agent, SELinux policies and kubeadm's containerd and tools.
- Each node OS enforces SELinux, with containerd's SELinux support and RKE2's and k3s's own policies. On kubeadm the control plane's static pods and kube-vip run as `spc_t`.
- The QEMU guest agent runs what Proxmox VE sends it unconfined, as a root shell would.
- Changing the node OS replaces the nodes one at a time once its template is built.
- Clusters are placed only on Proxmox VE nodes whose CPU runs their node OS, and are refused when none can.
- RKE2 and k3s have a template each per node OS, for their policies, and `kubehenge template` takes `--node-os`.
- The interface raises the cores to the add-ons' requests and shows them on the Add-ons step. Each class carries the figures (`kubehenge.dev/addon-cpu`, `kubehenge.dev/node-cpu`, [clusters.md](clusters.md#machines)).
- Kubehenge checks that control planes have the memory the add-ons add, with or without workers. The interface raises them to it.
- With every add-on but Rancher an RKE2 control plane needs 4720 MiB, where 4096 MiB ran out once Argo CD started. The figures are measured as each add-on is switched on ([clusters.md](clusters.md#machines)).

### Fixed

- Logging out works in the shared Headlamp.
- A template build leaves an AlmaLinux or Rocky Linux mirror serving under 100 kB/s for the next. It stayed down to 1000 bytes/s and could run past its 45 minutes.
- A refresh no longer fails when an AlmaLinux or Rocky Linux mirror caught syncing serves a broken file, such as a `repomd.xml` that is not XML.
- A k3s cluster with flannel runs kube-proxy in nftables mode, so a starting node's pods no longer lose every Service, the API server included, to the network policy controller.
- Kubehenge refuses a cluster whose cores fall short of what the distribution's, the CNI's and its own pods request, so no pod stays pending with `Insufficient cpu` on an idle node.
- Every add-on but Rancher fits on one worker of the default 2 cores on every distribution.
- A cluster's setup no longer fails when another create takes the VM ID Proxmox VE offered for its volume owner VM.
- A new kubeadm cluster's control-plane address no longer goes unanswered for about ten seconds during bootstrap.
- An RKE2 or k3s server whose etcd member is removed, as its control plane is replaced, stays down until its VM is deleted. A one-server cluster no longer loses quorum under load.
- The API server runs with a Go memory limit of 40% of the control plane's memory, half on k3s for the whole server process. A 4096 MiB kubeadm control plane survives all add-ons switching off.

### Removed

- Ubuntu templates are no longer made or selected.

### Security

- Backups are encrypted with the cluster's own keys, SSE-C for its resources and Kopia for its volumes' data.
- Etcd snapshots are encrypted with age to a key of the cluster's own and checked against etcd's checksum, and no etcd key or store credential is in the cluster.
- The forks' files and images are pinned by digest, and the management cluster's nodes pull the fork images only with the signature of the fork's release workflow.

## [0.2.0] - 2026-10-22

### Highlights

- Gateways and HTTPRoutes work in every cluster.
- Clusters ride out short API stalls without restarting their controllers.
- The installer finds the right Proxmox VE API address and CA by itself.

### Added

- Every cluster has the Gateway API's standard CRDs, so Gateways and HTTPRoutes work beside Ingresses. Upstream's admission policy refuses older or experimental CRDs over them.
- Traefik's Gateway `traefik-gateway` in `kube-system` listens for HTTP where Traefik does and takes HTTPRoutes from every namespace.
- RKE2's and k3s's Gateway API CRDs stay theirs while they ship them. Elsewhere Kubehenge brings its own release, never an older one over a newer.
- Istio's waypoints are Gateways of the class `istio-waypoint`.
- With `cluster_datastore_allocate`, a cluster may choose the newest Proxmox VE CSI plugin in the wizard, **Options** or `csi`. Its token then gets `Datastore.Allocate` on a storage of its own.
- An administrator can offer Proxmox VE's HA node-affinity rules as placements to cluster creators, who then need no `Sys.Audit` on `/`. It is off by default (`offer_ha_rules`).
- `--proxmox-insecure` makes the appliance, its providers, controller and clusters reach the API without verifying its certificate. `--upgrade --proxmox-ca` turns verification back on.

### Changed

- Controller managers, schedulers, the CSI controller and the Cilium operator keep their leader leases through a stall of up to 40 seconds rather than restart.
- The installer reaches the Proxmox VE API only at a name or address of the cluster's own nodes that its certificate covers. Where several are as good it asks, and where none is left it stops.
- Without `--proxmox-ca`, the installer finds the CA the API's certificate rests on in the node's trust store, else asks to accept the CA the API serves. The appliance and clusters get that CA alone.
- `--proxmox-ca` takes a bundle such as a whole trust store, reduced to the CA the certificate rests on, and a CA that is not self-signed.

### Fixed

- The health page reads a stopped container's log from its newest ended run, where a crash-looping pod's log sometimes showed an error.
- On k3s, replacing a single control plane no longer takes its etcd member down with restarting controllers.

### Security

- The installer's certificate checks trust only the CA file given, not the node's default trust store besides.

## [0.1.0] - 2026-10-22

### Highlights

- Kubernetes on Proxmox VE, from one install script and a web interface.
- Sign in with your Proxmox VE account and its permissions.
- kubeadm, RKE2 and k3s clusters, each walled off from the others.
- Add-ons from Headlamp and Rancher to monitoring, logs and Istio.

### Added

- One script on a Proxmox VE 9 node installs a small unprivileged container running Kubehenge's web interface. Users sign in with their Proxmox VE accounts and act with their own permissions.
- The appliance upgrades itself from a button, or automatically within a major version.
- The appliance's certificate is signed by the Proxmox VE cluster's CA or is your own, and can take a DNS name. It is renewed from the Proxmox VE shell, and the interface warns before it runs out.
- A Proxmox VE API whose certificate comes from another CA works too, with that CA given to the installer.
- The interface or the module in `management-cluster/` sets up a Talos management cluster of one or three VMs. It runs Cluster API with the Proxmox VE, kubeadm, RKE2, k3s and Helm add-on providers.
- The Proxmox VE provider is Kubehenge's own reproducible, signed build of an upstream commit after v0.9.1, which carries the fix kubeadm upgrades need.
- A distribution's controllers run only while a cluster uses it.
- The controllers hold their leader leases through the API stalls a disk clone on the same storage causes, up to 40 seconds.
- Every controller has a memory request, so a node short of memory does not evict it first.
- Workload clusters come from three ClusterClasses, kubeadm, RKE2 and k3s. They are created, scaled, upgraded one minor version at a time, repaired when nodes fail, and deleted.
- Each cluster gets the Proxmox VE cloud controller manager, the Proxmox CSI plugin, a kube-vip control-plane address and Traefik for ingress. Its CNI is the distribution's own, Cilium or Calico.
- `LoadBalancer` Services get addresses from a range on the nodes' network, with MetalLB (recommended) or kube-vip. A range that clashes with the nodes', the API address or another cluster's is refused.
- Pod and service ranges, OpenID Connect sign-in and automatic upgrades within windows are set per cluster.
- While a cluster has workers, its control-plane nodes are tainted and run only what has to run there. Without workers, the control planes run the workloads and get a worker's minimum on top.
- Control planes are sized by the distributions' server sizing guides, from 2 cores and 4096 MiB. A cluster whose control planes are too small for its workers is refused.
- The nodes that run the add-ons need room for each add-on's measured memory, and the interface raises the machines to it.
- Each cluster's Health page says whether it is healthy, changing, degraded or unreachable, and what needs attention first. It shows failing nodes, pods, volumes and add-ons, and each VM's CPU.
- Health reads inside the cluster with read-only identities of its own. Pods' logs need `Sys.Modify` on the cluster's pool and come from an identity that reads logs only.
- A cluster's VMs spread over every online Proxmox VE node, the nodes chosen by hand or one of Proxmox VE's HA node-affinity rules. The choice can change later.
- A node that goes down is left out within about 15 seconds, so replacement VMs go elsewhere.
- The cluster page shows where each VM runs and warns when control-plane VMs share a node.
- With Proxmox VE HA on, every cluster's control-plane VMs stay on separate nodes. HA restarts them elsewhere after a node fails, for clusters on shared storage that do not opt out.
- Headlamp runs per cluster, or shared in the appliance behind its sign-in.
- Rancher installs into a Kubehenge cluster, with the other clusters registered in it automatically.
- Monitoring with kube-prometheus-stack scrapes every node and control-plane component over verified, authenticated TLS.
- Logs run beside monitoring, with Grafana Alloy collecting on every node into Loki, kept 7 days in 10 GiB unless set otherwise. Loki lets in only requests with credentials RBAC permits.
- Pod security is a Pod Security Standard level enforced by Pod Security Admission, by Kyverno, or both. The namespaces of the components that need the host are exempt.
- CIS hardening is chosen at creation, beyond the CIS Kubernetes Benchmark baseline every cluster gets.
- Istio in ambient mode gives mutual TLS between the pods of enrolled namespaces, without sidecars. Switching it off takes the namespaces out of the mesh first.
- Cilium Cluster Mesh joins clusters of one namespace that run Cilium and list each other, so they reach each other's pods and global services. Peers come and go without restarts.
- An optional entry in the Proxmox VE interface leads to the appliance (`appliance/pve-entry/`), if the administrator agrees at install.

### Security

- The appliance installs only releases signed with the project's release key, unpacked where none of their entries can write outside their own directory.
- Each cluster has its own Proxmox VE pool, user and API token with rights on its own VMs only. A VM of its own owns its volumes, so a compromised cluster cannot reach another's.
- Only the cloud controller manager and the CSI plugin's controller hold the token, on control-plane nodes only.
- kubeadm clusters' kubelets serve certificates from the cluster CA, which the controller approves and the API server verifies.
- Every cluster audits its API server, encrypts Secrets in etcd, limits the rate of events and offers only strong TLS ciphers. It refuses requests without credentials beyond its health checks.
- Every cluster keeps its controller manager and scheduler on loopback and runs its kubelets on the kernel settings they expect.
- Every image, chart, provider file and tool Kubehenge deploys or builds with is named by its digest. Where bytes are not stable or carry no digest, a signature is required instead.
- RKE2 and k3s sign neither releases nor images, so they install from files checked against checksums recorded at first use.

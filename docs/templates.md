# VM templates

Every cluster's nodes are clones of a Proxmox VE VM template. `kubehenge template create` makes the template a distribution needs, through the Proxmox VE API alone. It needs no SSH to the Proxmox VE host and no build tools beside the `kubehenge` command. In the appliance, administrators build and delete them on the Administration page instead, with their own session ([install.md](install.md#create-the-vm-templates)).

| Distribution | Template | One per |
| --- | --- | --- |
| Talos | a nocloud disk of the release, baked from Sidero's imager, installer base and QEMU guest agent, each pinned by digest. Talos is its own OS, so no node OS is part of it. Only pinned releases are offered. Talos clusters' new machines clone it and are then upgraded in place to the cluster's release | Talos release |
| RKE2, k3s | a node OS with cloud-init, the QEMU guest agent and the distribution's SELinux policy. The distribution installs itself when a node boots, from files checked against the checksums recorded for its release ([architecture.md](architecture.md#each-clusters-own-corner-of-proxmox-ve)) | distribution and node OS |
| kubeadm | a node OS with cloud-init, the QEMU guest agent and containerd. The kubelet and kubeadm come from pkgs.k8s.io as Kubernetes' installation guide sets them up. The control-plane images are pulled ahead, each kept only once Kubernetes' release signature for it checks out. containerd is set to kubeadm's pause image | node OS and Kubernetes version |

## Node OSes

The nodes of RKE2, k3s and kubeadm clusters run a node OS. Each cluster chooses it with its `nodeOS` variable, in the wizard or under **Options**. Changing it replaces every node with a clone of the new node OS's template, one at a time as in an upgrade. That template has to be built first.

| Node OS | Built as | CPU type at the least | |
| --- | --- | --- | --- |
| AlmaLinux 10 | image mode: a bootable container image (bootc) made of AlmaLinux's own packages, `/usr` read-only | `x86-64-v2-AES` | the default |
| Rocky Linux 10 | image mode, made of Rocky Linux's own packages, `/usr` read-only | `x86-64-v3` | |
| openSUSE Leap 16.1 Immutable | transactional: a read-only root that only `transactional-update` changes, as a new snapshot | `x86-64-v2-AES` | not offered until openSUSE releases Leap 16.1 |

A node OS whose CPU type is above `x86-64-v2-AES` stops at boot on an older CPU. Its template is built only on a node whose CPU reaches that level. Its clusters are placed only on such nodes. A cluster is refused that node OS when none of the Proxmox VE nodes it may use has one.

### What a node holds

Every node OS holds only what a node needs:

- Its family's minimal system, cloud-init and the QEMU guest agent.
- chrony, enabled, as its time daemon (Talos keeps its own), because a VM's host corrects its clock only on resume and migration. The bake checks that `chronyd` is enabled and that `chronyc tracking` answers.
- The SELinux policy packages and the kernel modules a pod network bridges through.
- For kubeadm, containerd and the kubelet's tools.
- For RKE2 and k3s, their prerequisites and SELinux policy.

`/usr/local` is writable for them to install into at boot (in image mode it lives in `/var`, labelled as `/usr/local` would be).

Nothing on a node updates itself. A new build of its template brings the updates ([below](#the-weekly-build)).

### Settings clones take

Clones take three settings from the template. They start with their Proxmox VE host (`onboot`). Proxmox VE backup jobs skip their disks (`backup=0`) and the guest agent never freezes them for one. A node holds nothing to keep, and a restored node would bring back a stale etcd member. Back a cluster up with [etcd snapshots](clusters.md#etcd-snapshots) and the backups add-on.

### SELinux

SELinux enforces on every node, with the targeted policy, never permissive. containerd runs with its SELinux support on. Pods therefore run confined as `container_t`. RKE2 and k3s are started with `selinux: true` and their own policy (`rke2-selinux`, `k3s-selinux`).

On kubeadm nodes, kube-vip and the control plane's static pods (etcd, API server, controller manager, scheduler) run as `spc_t` through kubeadm patches. That type, for containers that manage the host, lets them read the node's certificates and keep etcd's data on the host. Every other pod stays confined.

### FIPS mode

An RKE2 cluster's node OS can run in FIPS mode, as `almalinux-10-fips` or `rocky-10-fips`. Its nodes boot with the kernel argument `fips=1`. Every crypto library takes the `FIPS` policy of `update-crypto-policies`. The build fixes both. FIPS mode therefore has template lines of its own, such as `rke2-almalinux-10-fips`.

Each build checks in its own boot that `/proc/sys/crypto/fips_enabled` reads 1 and that the policy is `FIPS`.

The workload cluster test runs an RKE2 cluster in FIPS mode with Canal. On `rocky-10-fips` the parts `etcd`, `machines`, `addons-a`, `addons-b` and `addons-d` pass. On `almalinux-10-fips` the `machines` part passes. The other parts have not run there.

| | FIPS mode |
| --- | --- |
| AlmaLinux 10 | Template proven: the end-to-end template test builds one and boots a clone in FIPS mode. RKE2 clusters supported, tested with the `machines` part. FIPS mode as the family sets it in image mode. No FIPS 140-3 certificate covers the release's modules |
| Rocky Linux 10 | Template proven: the end-to-end template test builds one and boots a clone in FIPS mode. RKE2 clusters supported, tested with every part. Built as AlmaLinux 10. No FIPS 140-3 certificate covers the release's modules |
| openSUSE Leap 16.1 | Not offered |
| RKE2 | Supported on `rocky-10-fips` and `almalinux-10-fips` with Canal. On Rocky Linux 10 with Canal, every node read `fips_enabled` as 1, and `rke2`, `kubelet` and `containerd` were BoringCrypto builds. RKE2 builds every release with BoringCrypto, a FIPS 140 validated module, so the [release pins](architecture.md#release-pins-for-rke2-and-k3s) stay the same. Canal is the only CNI it builds so. A cluster in FIPS mode is refused Calico and Cilium |
| k3s | Refused: k3s is not built for FIPS mode |
| kubeadm | Refused: the upstream Kubernetes binaries, containerd and etcd are not built or documented for FIPS mode |
| Talos | Not offered: Sidero Labs builds Talos for FIPS mode in its Enterprise Image Factory alone |

The parts Kubehenge adds to every cluster run their projects' own builds, which are not FIPS builds. That covers kube-vip, the Proxmox CSI plugin, Traefik and the add-ons.

### The guest agent

The guest agent runs the commands Proxmox VE sends it (guest-exec) as root unconfined, as a root shell would. Cluster API's Proxmox VE provider asks cloud-init through it whether a node has booted. The controller's etcd restore runs through it. Proxmox VE lets only holders of `VM.GuestAgent.Unrestricted` send them, who could run anything in the VM anyway.

The agent also hands out the node's boot log to holders of `VM.GuestAgent.FileRead`. The log is cloud-init's output and a copy of its boot's journals (cloud-init, NetworkManager, containerd, the kubelet, RKE2 or k3s). A timer writes the copy into `/var/log/kubehenge` every 15 seconds from 5 seconds after boot, the last 200 lines of each. It is readable by root alone.

The node's SELinux policy lets the agent read those files and no others of `/var/log`. Every build proves through Proxmox VE that it hands them out ([troubleshooting.md](troubleshooting.md#a-nodes-boot-log)).

### Image checks

Each Kubehenge release makes templates from one build of each node OS's cloud image, pinned by its SHA-256. Before Proxmox VE downloads it, the pin is checked against its publisher's signature over its checksum. The publisher's key is embedded in Kubehenge and known by its fingerprint.

The image comes from the publisher's mirror (`repo.almalinux.org`, `dl.rockylinux.org`). Once a newer minor release of the node OS replaces it there, it comes from the publisher's vault (`vault.almalinux.org`, `dl.rockylinux.org`).

### Where packages come from

Every package a build installs comes from the image's minor release, such as 10.2. A newer minor release reaches templates only with a Kubehenge release that pins its image. Once the publisher moves the minor release to its vault, the build reads every repository of the node OS there. kubeadm's containerd comes from the same minor release's EPEL folder. On Rocky Linux it comes from EPEL's archive once EPEL moves the folder there.

The build reads the node OS's repositories from the publisher's own server (`repo.almalinux.org`, `dl.rockylinux.org`), never from a community mirror.

### Package checks

Every package a build installs is signed, and checked against a key accepted only with its known fingerprint. The keys are the family's own, pkgs.k8s.io's for kubeadm and Rancher's for the RKE2 and k3s policies. For kubeadm's containerd, which the EL families do not carry, the key is EPEL's (on AlmaLinux, AlmaLinux's own build of EPEL for `x86-64-v2`).

The indexes of pkgs.k8s.io's and Rancher's repositories are signed and checked too. k3s publishes its policy for EL 10 only in its testing channel, whose index it signs. Its stable channel has only EL 9's, unsigned.

An image-mode build takes `bootc-base-imagectl`, which composes the minimal system, and its manifests from CentOS Stream's bootc image, pinned by digest.

## Create

Signed in with [`kubehenge login`](clusters.md#from-the-command-line), every `kubehenge template` command goes through the interface, as the Administration page does, with the login's rights and the page's checks. It needs no Proxmox VE token and no `KUBECONFIG`. `create` follows the build the interface runs to its end, and ending the command leaves it running there. Without a login the commands reach Proxmox VE with an API token, as below. That is how the appliance and automation use them. The flags the interface has no counterpart for (`--pool`, `--vm-id-range`, `--keep-on-failure`, several nodes in `--node`, `delete --roll-clusters`) take that way too. `kubehenge logout` goes back to it.

```sh
export KUBEHENGE_PROXMOX_URL=https://pve.example.org:8006
export KUBEHENGE_PROXMOX_TOKEN='root@pam!kubehenge=...'   # or --token-file <file>
kubehenge template create talos --node pve1
kubehenge template create rke2 --node pve1 --storage shared-storage
kubehenge template create k3s --node-os rocky-10 --node pve1 --storage shared-storage
kubehenge template create kubeadm --kubernetes-version v1.36.5 --node pve1
```

`--node-os` chooses the node OS, `almalinux-10` unless set. For RKE2, `almalinux-10-fips` or `rocky-10-fips` builds it in [FIPS mode](#fips-mode). A Talos template takes none.

A node OS template is built by a VM of its own, which boots the family's cloud image. That VM has no network card. The command or the appliance downloads every package, key and image the build needs, checks each against its publisher's signature, checksum or digest, and gives the VM one read-only disk of its own that holds them. In image mode the VM composes the node image from those packages and checks it with `bootc container lint`. It installs the image onto the template's disk, then boots it once on its own. A transactional node OS installs what a node needs as a new snapshot and reboots into it.

A Talos template is baked by the same kind of VM, with the same read-only disk. That disk holds Sidero's pinned imager, installer base and QEMU guest agent as images, each checked against its digest. The VM runs the imager with no network and writes the disk it makes onto the template's own. That disk is never booted. Baking takes about 2 to 4 minutes.

The machine that runs the command, or the appliance, reaches the package repositories and registries, through the proxy given to it. Template build sources cannot be mirrored, so a site needs direct or proxy access to them. The disk that holds them is written once, straight from the downloads, and removed afterwards, and so is a half-made one if the build fails. An RKE2 template on AlmaLinux needs about 0.4 GiB of free space where the runner works, a kubeadm one about 0.7 GiB. The build checks the room first and refuses with the figure it needs. The command has no network flags, since no template's build has a network.

Behind a proxy or TLS inspection, set `HTTPS_PROXY` and `NO_PROXY`, and point `KUBEHENGE_PROXY_CA_FILE` at a PEM file with the root CA you give the appliance. The command adds the copy of the root that Go-based tools such as podman need, as the appliance does.

Its cloud-init data comes on an ISO uploaded to `--iso-storage` (the node's first ISO storage by default) and removed afterwards.

### Reuse and failures

Creating is idempotent. It reuses a template with the same tags in the template pool. For a node OS template, any build of it counts ([Builds](#builds)). One with those tags in another pool is not reused, since clusters cannot clone from it. `--new-build` makes a new build of a node OS template even when one exists.

A failed run removes what it made. `--keep-on-failure` leaves the VM for inspection. A later run refuses to start until it is removed.

## How clusters find them

Each template carries at most three Proxmox VE tags: `kubehenge`, its line and, for a node OS template, its build. A line names the distribution and node OS, such as `rke2-almalinux-10`, `rke2-almalinux-10-fips` in FIPS mode, `kubeadm-v1.36.5-rocky-10` or `talos-v1.14.5`. Cluster API's Proxmox VE provider selects the one template that carries all of a machine's tags. A tag you add to a template changes nothing, as long as no second template carries the same Kubehenge tags.

A template has no network card, one core and 512 MiB. Each clone gets the network, size and disk its machine asks for. A clone keeps its template's tags. Its notes name its cluster, its role and its pool.

### Builds

A node OS template is a line of builds. Each build is a template of its own, named after the time it was made, such as `kubehenge-rke2-almalinux-10-build-202610180100`. It is tagged with that time (`build-202610180100`) beside the line's tag.

A cluster's machines clone the newest build of their line made by the cluster's node image time. That time moves only when the nodes are refreshed ([clusters.md](clusters.md#node-image-refresh)). Scaling up or replacing a failed node therefore clones the build the other nodes run.

Talos templates have no builds. Talos nodes take their updates by upgrading Talos.

### Kernel check

A build records its kernel and a hash of its packages in the template's notes when it ends. The refresh compares each build with the previous one of its line. An older kernel means the build read an older copy of the repositories ([where packages come from](#where-packages-come-from)).

Such a build is kept out of the builds clusters move to. The Administration page marks it "Skipped, older kernel". The controller asks for another build an hour later, up to 3 times. After the third, the build stays out until a newer one arrives. A build from before this check is never older.

### Hardware of clones

Clones keep the template's CPU type and the options of its disk. A new build takes those of the newest build of its line. The weekly build therefore changes nothing. A line's first build takes the defaults unless the command says otherwise.

| Option | Flag | Default |
| --- | --- | --- |
| CPU type | `--cpu-type` | the least its node OS runs on, `x86-64-v2-AES` for most |
| SSD emulation | `--ssd` | on |
| Discard | `--discard` | on |
| IO thread | `--iothread` | off |
| NUMA | `--numa` | off |

The options are booleans: `--iothread` switches one on, `--ssd=false` switches one off. The Build template dialog has them under **Hardware**, each as **Keep newest build's**, **On** or **Off**.

#### Option details

- **CPU type** is `host`, a Proxmox VE model such as `Haswell`, or `custom-` and a lower case name. Any other is refused.
- **Discard** passes the guest's trims on to the storage, which gives back thin-provisioned space. It needs a storage that supports it.
- **IO thread** serves the disk from a thread of its own. It sets the disk controller to `virtio-scsi-single`.
- **NUMA** gives the guest a NUMA topology, so its machines need at least 2 cores each. A cluster with fewer is refused however it is created.

#### Default CPU type or host

The default CPU type lets a VM migrate between nodes of different CPUs. It hides the CPU's own model. The node's kernel therefore runs the Meltdown and MDS mitigations, which cost most on Intel hosts. `--cpu-type host` shows the clones the node's own CPU. Then they migrate only between nodes with the same one.

#### Where it is recorded

Each template records its hardware in its notes, on a line such as `kubehenge-hardware: x86-64-v2-AES,ssd,discard`. The hardware never changes which template a cluster gets.

The Templates view and `kubehenge template list` show the hardware. A template without that line was made before Kubehenge recorded it.

A cluster is placed only on the Proxmox VE nodes whose CPU reaches the level of its templates' CPU type. It is refused when no allowed node does. A model such as `Haswell` counts as the level its CPU needs. `host` and custom models count as none.

### Disk speed

A control plane's etcd needs a disk that syncs its write-ahead log in under 10 ms at the 99th percentile, so local SSD or NVMe storage. Kubehenge raises the `EtcdDiskSlow` warning above 25 ms. See [etcd storage](clusters.md#etcd-storage).

### Not available yet

GPUs, PCI passthrough, extra disks and huge pages cannot be set. Cluster API's Proxmox VE provider has no fields for them. A VM edited by hand loses the change when its node is replaced.

## Templates on a further Proxmox VE

A cluster on a [location](install.md#further-proxmox-ves) uses only the templates there. `--location` builds one:

```sh
kubehenge template create rke2 --location pve2
```

The location's builder token, node, storages and template pool come from the management cluster your `KUBECONFIG` names. A flag replaces any of them, and `--token-file` takes another token.

While the template refresh is on, it also builds for each location, in a Job of its own. A location that does not answer holds only its own templates and clusters.

## The weekly build

While the management cluster's template refresh is on (the default), a CronJob in it builds every node OS template again each week. It runs Sunday at 01:00 UTC unless the `template_refresh` settings (`weekday`, `time`, `time_zone`) say otherwise. Each build has the updates its node OS published since. The CronJob rebuilds:

- RKE2's on the default node OS,
- every RKE2 and k3s template in the template pool, and
- the kubeadm template of each Kubernetes version and node OS a kubeadm cluster runs.

### Cleanup and failures

The run then deletes the builds nothing needs. Of each line it keeps the two newest and any older one that a cluster's machines run or a new machine will clone from. A kubeadm line no cluster runs or can upgrade to keeps only its newest build, and none once a newer patch release of the same minor version and node OS has one.

A build that fails does not stop the others. The next run starts over. The Administration page shows the last run with its log. **Rebuild all**, under Build template, runs it again.

### Kubeadm patch releases

The run also builds the kubeadm template of the newest patch release of each minor version a kubeadm cluster runs. It does the same for the next minor version. Without one, a kubeadm cluster is offered no patch release. The release is read from `dl.k8s.io/release/stable-1.<minor>.txt`. Such a template is built only while it has no build.

`kubeadm_patches: false` in the `template_refresh` settings, or `--kubeadm-patches=false`, switches this off.

### The command

The CronJob runs `kubehenge template refresh` with an API token of its own, made for it alone ([install-settings.md](install-settings.md#what-the-template-builds-may-do)). One run at a time holds a Lease for the first Proxmox VE, and one for each location. The schedule, Rebuild all and a cluster creator's request therefore never build at once on the same one.

```sh
kubehenge template refresh --node pve1 --storage shared-storage --import-storage local --pool kubehenge-templates --namespace kubehenge-system --class-namespace kubehenge-system
kubehenge template refresh --missing kubeadm-v1.36.5-almalinux-10 --missing-only --node pve1 --namespace kubehenge-system --class-namespace kubehenge-system
```

It reads the clusters from the Kubernetes cluster its kubeconfig or service account names. `--keep` and `--soak` set how many builds stay and how old a build is before clusters move to it.

### Talos templates

The refresh also makes the missing Talos template of each release a Talos cluster runs or boots. It never builds a Talos template again, since a release's image does not change. Of each Talos minor version, the two newest releases' templates stay. Any older one stays too if:

- a cluster boots or is upgraded to it,
- a machine about to be created selects it, or
- the run was asked to make it.

A cluster creator's request names a Talos template as `talos-v1.14.5`.

## Requirements

### Storage and nodes

- In a Proxmox VE cluster, templates should go on shared storage, so that clones can start on any node. Without `--storage`, the command takes the shared storage with the most room that allows disk images, and asks for `--storage` when there is none. On a one-node cluster it falls back to the node's own storage with the most room.
  - On storage that is not shared, the command says so. Clusters then run only on the template's node.
- The storage given with `--import-storage` (`local` by default, else the only storage with that content type) must allow the `import` content type.
- The ISO storage must allow `iso`. Without `--iso-storage` it is the first one the token can write to.
- The build checks the content types, the storage privileges and the datacenter's tag options before it downloads anything.
- `--node` takes several nodes separated by commas, and the chart's `templateRefresh.node` takes a list the same way. The build runs on the first that is online and whose CPU runs the node OS.

### API token

- The API token needs what the weekly build's own token holds ([install-settings.md](install-settings.md#what-the-template-builds-may-do)):
  - On the template pool (`--pool`, `kubehenge-templates` by default), propagated: `Pool.Audit`, `VM.Allocate`, `VM.Audit`, `VM.Config.CDROM`, `VM.Config.CPU`, `VM.Config.Disk`, `VM.Config.HWType`, `VM.Config.Memory`, `VM.Config.Network`, `VM.Config.Options`, `VM.GuestAgent.Unrestricted` and `VM.PowerMgmt`.
  - On the storages of `--import-storage` and `--iso-storage`: `Datastore.Allocate`, `Datastore.AllocateTemplate` and `Datastore.Audit`.
  - On the storage of `--storage`: `Datastore.AllocateSpace` and `Datastore.Audit`.
  - On `/nodes/<node>` of `--node`: `Sys.AccessNetwork` and `Sys.Audit`.
  - On `/`, and on `/nodes` propagated: `Sys.Audit`.

  A token of a user with the Administrator role on `/`, such as `root@pam`'s in the examples, holds all of them.

## List and delete

```sh
kubehenge template list
kubehenge template delete kubeadm --kubernetes-version v1.36.5
kubehenge template delete rke2 --build build-202610110100
```

Both work in the template pool, `--pool` as for create. `--pool ''` covers every pool. Delete takes every build of a node OS template, `--node-os` as for create, or the one `--build` names.

Delete refuses a build a cluster's machines are cloned from, as the Administration page does. It names the clusters. Signed in, the interface decides. Without a login it reads which clusters those are from the management cluster `KUBECONFIG` points at (`--class-namespace` if Kubehenge is not in `kubehenge-system`).

A build a cluster does not run yet is moved to by [`kubehenge template rollout`](upgrading.md#rolling-a-build-out-now). `--roll-clusters` deletes such a build anyway, for one found broken. The clusters that run it have their nodes replaced at once, outside their upgrade windows, with clones of the build before it. The last build of a template is never deleted while a cluster runs it.

# Testing

Kubehenge is tested in four tiers. Only the last needs Proxmox VE.

| Tier | What it checks | Needs Proxmox VE |
| --- | --- | --- |
| Lint and static | Every language and file type at its strictest settings, the known vulnerabilities the Go code reaches and the charts' values against their schemas. | no |
| Unit | The interface's backend and frontend, the template rendering and the fuzz tests' seeds. `go test -fuzz` runs one for longer. CI fuzzes every one for 3 minutes on each pull request and for half an hour each week (`.github/workflows/fuzz.yml`). | no |
| Integration | The Helm charts and Kubehenge's controllers against a real Kubernetes API server ([steps](#the-integration-test)). It carries the CRDs of the Cluster API releases the management cluster installs and of the Cluster API operator. The tests also cover server-side apply, status and scale. | no |
| End to end | Real clusters of VMs on Proxmox VE, through the `make e2e-*` commands below. The workload cluster test runs for each distribution and add-on, with each CNI and node OS in turn, with and without CIS hardening. | yes |

A ClusterClass or add-on is listed as supported only after the end-to-end tier ran it in CI on the current Proxmox VE release.

## Running them

`make test` runs `make lint` and `make unit`. `make integration` runs on its own. Their steps run side by side, one per CPU. Each also runs alone, such as `make unit-go` or `make lint-web` (see the `Makefile`).

The frontend's packages are installed again only when `web/package-lock.json` changes. The frontend is built again only when one of its sources does. Every Go step first downloads the Gateway API's install file the controller carries, once per release (`make gateway-api`). It refuses the file unless it matches the SHA-256 in the `Makefile`.

Every `tofu` the `Makefile` and the end-to-end tests run installs the module's providers from one mirror alone (`make providers`, `scripts/providers.sh`). The mirror is filled again only when `management-cluster/.terraform.lock.hcl` changes, and each package must match its checksum there. The downloads switch to GitHub's API, with `GITHUB_TOKEN` when set, once GitHub's release address fails.

| Command | What it runs | Needs |
| --- | --- | --- |
| `make lint` | Lint and static: Go (golangci-lint with every linter but those that contradict Go's conventions, gofumpt), a build of the command line for the arm64 systems it is released for, the editor analysers that golangci-lint lacks (`gopls check`), the known vulnerabilities the Go code reaches (govulncheck), the frontend (oxfmt, type-aware oxlint, TypeScript), CSS (stylelint), the Proxmox VE entry's script (oxfmt, oxlint), British English spelling (typos), shell (ShellCheck with every optional check, shfmt), Terraform/OpenTofu (fmt, validate, TFLint), the Helm charts with their values, the workflows (actionlint, zizmor), YAML (yamllint), Markdown (markdownlint), Renovate's config (its own validator, strict) and the e2e image's Dockerfile (hadolint). `make fmt` rewrites what the format checks refuse. | the tools from `scripts/tools.sh` |
| `make unit` | Unit: the Go packages under the race detector (the interface's API against a fake Proxmox VE and management cluster), the frontend (Vitest, with axe on every page and dialog), each Terraform/OpenTofu configuration against mocked providers and the shell scripts' own tests (`test/unit/`). These cover how the installer chooses the Proxmox VE API's address and CA, against certificates they make and a TLS server on loopback. | Go, Node.js, OpenTofu, openssl, Python 3 |
| `make website-check` | Lighthouse CI over the built website, mobile and desktop, each limit against the median of 5 runs. CI runs it on every pull request that changes the site. | Node.js |
| `make website-links` | Every link inside the built website (run `make website` first), offline: each must land on a page and a heading the site made (lychee). CI runs it on every pull request that changes the site. | lychee |
| `make links` | The outside links of the README, `docs/` and the built website (lychee). CI runs it every night. | Node.js, lychee |
| `make integration` | Integration ([steps](#the-integration-test)). | Linux on amd64. Go, Helm, curl. envtest's kube-apiserver and etcd and the providers' CRDs are downloaded on the first run and checked against their checksums (`test/integration/assets.sh`). |
| `make verify-providers` | The providers from Kubehenge's forks, as the module pins them. Each Talos provider's release files have the SHA-256 `versions.tf` names, and their components the pinned image. Files and image carry the build provenance of the fork's release workflow at that version's tag, the image also its cosign signature. CI runs it beside the other tiers, so a pin Renovate moves is checked before it is merged. | the GitHub CLI (signed in, or `GH_TOKEN`), cosign, curl |
| `make e2e-templates` | Create Talos's template, kubeadm's on every node OS offered and RKE2's on every FIPS node OS. The workload cluster tests make RKE2's and k3s's others. Find each again instead of rebuilding it. Clone and boot it as Cluster API does with a larger disk. Check from inside that it is a fresh first boot of its node OS, grown to its disk, with SELinux enforcing and nothing denied. A FIPS clone also boots with `fips=1`, `fips_enabled` at 1, dracut's `fips` module, the `FIPS` policy and OpenSSL's `fips.so`. Delete it and check nothing is left. A node OS no node's CPU runs is skipped. CI runs it in three lanes, `templates-talos`, `templates-os-a` and `templates-os-b`. `KUBEHENGE_E2E_TEMPLATES_PART` (`talos`, `os-a` or `os-b`) runs one part, and the two `os` parts split the node OSes in halves. Unset, it runs all. | a Proxmox VE host. [Settings](#pkgtemplatese2e_testgo). |
| `make e2e-rancher` | A one-node k3s cluster installs Rancher at a name the test resolves to the cluster's virtual IP, `rancher.kubehenge.test` by default. curl's `--resolve` does so on the test machine and k3s's CoreDNS in the registered cluster. No DNS record or outside service is involved. Another one-node k3s cluster registers on its own (agent pinned to Rancher's CA), leaves with Rancher cleaning up inside it, and registers again. Rancher's cluster is held at the Kubernetes versions Rancher runs on. The registered cluster, which has no identity provider, switches GitOps on with Argo CD, whose local admin signs in with the generated password. Deleting the registered cluster removes it from Rancher first, and nothing is left. Both run without workers, at the least memory and cores that allow it. | a running management cluster (`KUBECONFIG`), the k3s template. [Settings](#teste2eranchersh). |
| `make e2e-cluster-mesh` | Two one-node k3s clusters run Cilium, each listing the other. They get Cilium cluster ids of their own and are linked through their clustermesh-apiservers on the virtual IPs. A pod of one reaches a pod of the other by address and through a global service. Both back up to an S3 store the test serves. The second shares the first's Kopia password and reads its backups from the start. A namespace with a Secret and a volume, backed up in the first, is restored into the second through the interface's identities, data included. Once one stops listing the other the link goes, with an event saying why. Once one leaves the mesh, its clustermesh-apiserver, peers and certificates go. Nothing is left. It prints the clustermesh-apiserver's memory. | a running management cluster (`KUBECONFIG`), the k3s template. A backup target served from the test machine, as for the workload cluster test. Settings in [cluster-mesh.sh](#teste2ecluster-meshsh) and [backups.sh](#teste2ebackupssh). |
| `make e2e-autoscaler` | A one-node k3s cluster has one pool autoscaled from 0 to 2 workers by node label. The autoscaler of the cluster's Kubernetes minor runs in the management cluster, pinned by digest and named by the admission policy. The pool carries its capacity and labels, while the control plane stays tainted. A pod waiting for room brings a worker up from none, a second pod a second worker. With both gone, the pool goes back to none after a minute. Switching autoscaling off removes the autoscaler's Deployment, Secret, account, rights and policy entry in the management cluster. In the cluster it removes its account, rights and status. The pool loses its capacity and is fixed at 0, and the control plane is untainted. Delete, check nothing is left. It prints the most VMs at once, three, and the autoscaler's memory. | a running management cluster (`KUBECONFIG`), the k3s template. [Settings](#teste2eautoscalersh). |
| `make e2e-services` | A one-node Talos cluster marked for the shared services comes up with its registry. A second marked cluster is refused. A push without the password is refused. An image is pushed with it and pulled without it, and a public image comes through the cache. Deleted and made again, the cluster comes up with the same address and CA, and the delete says that the images go with it. Delete, then remove the address and CA. | a running management cluster (`KUBECONFIG`), the Talos template. [Settings](#teste2eservicessh). |
| `make e2e-services-metrics` | A one-node services cluster takes metrics and logs, and a second one-node cluster's arrive there under its name. Prints what the central Prometheus and Loki use. | as above. [Settings](#teste2eservices-metricssh). |
| `make e2e-services-argocd` | A one-node Talos services cluster offers its Argo CD, and a second cluster is deployed to from it and may deploy nowhere else. The services cluster, deleted and made again, picks the second one up. Moved out, the second keeps what was deployed. | a running management cluster (`KUBECONFIG`), the Talos template. [Settings](#teste2eservices-argocdsh). |
| `make e2e-services-mirrors` | Another cluster asks for the shared registry and reports connected, and an image it pulls shows in the registry. With the services cluster deleted, it pulls from the real registry and can still be deleted. Delete, then remove the address and CA. | as `e2e-services`, and `KUBEHENGE_E2E_CLIENT_ENDPOINT` and `KUBEHENGE_E2E_CLIENT_ADDRESSES`. |
| `make e2e-services-store` | A one-node services cluster comes up with its backup store. A cluster's key writes and reads its own folder, and is refused another's and the bucket's list. A store made again takes the same key. | as `make e2e-services`, and addresses for a second cluster that stays paused. |
| `make e2e-services-scanning` | A one-node cluster scans on its own and names the namespace of an old image. With its memory full, a scan job waits and no pod leaves. A services cluster's scanner then takes over, and once that cluster is deleted the cluster scans on its own again. Delete, then remove the address and CA. | as `e2e-services`, and `KUBEHENGE_E2E_CLIENT_ENDPOINT` and `KUBEHENGE_E2E_CLIENT_ADDRESSES`. |
| `make e2e-control-plane-ha` | A k3s cluster's control plane grows from one server to three, each a ready etcd member. The server holding the cluster's virtual IP is stopped, and another takes the address within the lease. The API there takes writes on two of three etcd members. The control plane's health check then replaces the dead server and removes its VM. The control plane shrinks back to one server and keeps what was written. The firewall checks ([below](#the-firewall-checks)) run on the same cluster. | a running management cluster (`KUBECONFIG`), the k3s template, six node addresses. [Settings](#teste2econtrol-plane-hash). |
| `make e2e-change-mix` | The nightly run only. A cluster of one distribution starts without CIS hardening and takes three of the changes a user makes to a running cluster, drawn from a seed ([steps](#the-change-mix-test)). Each is waited for until the cluster is settled, and each that can be undone is undone. The health the interface shows is read every 15 seconds meanwhile. | a running management cluster (`KUBECONFIG`), the template of the drawn distribution, four node addresses. [Settings](#teste2echange-mixsh). |
| `make e2e-two-nodes` | On a Proxmox VE cluster of two nodes sharing a storage. A cluster on an SDN VNet that only the second node has is accepted there and refused on the first, naming the VNet, in a server-side dry run with `kubectl`. A k3s cluster kept to the second node (`allowedNodes`) is cloned there from a template on the shared storage. It comes up across the nodes' network. Kept to the first and rolled out, every machine replaced moves there. The cluster's node list, read as the controller's token reads it, names both nodes, and still does with one down. With the second node out of the Proxmox VE cluster, Kubehenge leaves it out of the cluster's placement within seconds. The cluster, let onto every node again, keeps to the first and grows there. With the first node's API not answering and the cluster's calls going to the second node's address, the cluster grows by a worker with a volume, on the first node. With the second node back, a StorageClass on storage local to each node takes the control plane out of HA. A worker moved live to the second node then takes its zone and its new volumes. With the class removed, the control plane is in HA again. Delete, check nothing is left. | a running management cluster (`KUBECONFIG`) on the first node, the k3s template on the shared storage, such a VNet in the management cluster's `workload_bridges`, commands that take the second node out and back, and the first node's API down and up, with the second node's API address. [Settings](#teste2etwo-nodessh). |
| `make e2e-interface` | Make the web interface's kubeconfig as the appliance does after setting the management cluster up, and check its rights. It sees clusters, machines and Kubehenge's ClusterClasses everywhere. It reads (without changing) the MachineDeployments, MachineHealthChecks, control planes, add-on releases and events the health page shows. It creates, changes and deletes clusters and reads Secrets only in its own namespaces, and does nothing else. | a running management cluster with an admin kubeconfig in `KUBECONFIG`, its API in `KUBEHENGE_E2E_API_ENDPOINT`. `KUBEHENGE_E2E_NAMESPACE` adds one of the module's `extra_cluster_namespaces` to the check. |
| `make e2e-node-image-refresh` | A one-node k3s cluster runs the only build of k3s's template on the default node OS. A run of the weekly template build, asked for as the interface's Rebuild all asks, makes a new build. It hands out its boot log through its guest agent. While the upgrade window is closed, the controller holds the cluster on its old build (`kubehenge.dev/node-image-held`). Once it opens, the node is replaced by a clone of the new build. A second run makes a third build and deletes the first, which nothing runs any more. Changing the node OS to Rocky Linux 10 replaces the node with a clone of that template on an `x86-64-v3` CPU type. It runs with SELinux enforcing and nothing denied. The controller reads its boot log (cloud-init's output and the journals of cloud-init and k3s) through its guest agent on request. Nothing is left. | a running management cluster (`KUBECONFIG`) with its template refresh on and no soak (`template_refresh.soak_hours = 0`). k3s's templates on the default node OS and on Rocky Linux 10. CI makes the Rocky Linux one only after the two runs, which then build none of their own. [Settings](#teste2enode-image-refreshsh). |
| `make e2e-appliance RELEASE=<archive> NEWER=<archive> NEWEST=<archive> SETTINGS=<file>` | The appliance's install, upgrades and removal, a sign-in with an API token, a restart of the service during an apply, and an upgrade cut off in its swap, undone before the service starts, the installer's summary shown whole in an 80x24 terminal, a terminal closed while Proxmox VE unpacks the template, and an API certificate sent without its intermediate ([steps](#the-appliance-test)). | root on a Proxmox VE node, jq, curl and openssl. SeaweedFS, which it downloads. Three archives from `make dist` with rising `VERSION`s, built with `RELEASE_PUBLIC_KEYS` set to the public key of a key made with `kubehenge release keygen`, whose file `KUBEHENGE_E2E_RELEASE_KEY` names. The management cluster's settings as a JSON file, as the interface's setup sends them. [Settings](#teste2eappliancesh). |
| `make e2e-appliance-upgrade PUBLISHED_INSTALL=<install.sh> PUBLISHED=<archive> RELEASE=<archive> SETTINGS=<file>` | The upgrade a user makes: the latest published release installed, then the tree under test on top of it. An export imported into a reinstalled appliance applies without replacing anything ([steps](#the-appliance-upgrade-test)). | root on a Proxmox VE node, jq and curl. The published release's `install.sh` and archive. An archive from `make dist` whose `VERSION` is above the published one. The management cluster's settings as the published release's interface takes them. `KUBEHENGE_E2E_CONTROLLER_IMAGE` names the controller image of the tree under test. [Settings](#teste2eappliance-upgradesh). |
| `make e2e-management-grow DIR=<dir>` | The management cluster grows from one node to three through the module ([steps](#the-management-grow-test)). | As for `make e2e-management-cluster`, and jq and talosctl. `TF_VAR_node_memory_mb` sets the nodes' memory, 3584 MiB by default (`test/e2e/management-grow.sh`). |
| `make e2e-volumes` | As Kubehenge's controller, create a cluster's pool, user, token and volume owner VM. Make volumes as the CSI plugin does on every node's local storage. Delete one through the owner VM with the cluster's token, the owner moving to the volume's node. Remove the cluster and check every volume, the owner, the pool and the user are gone. | a Proxmox VE host with the management cluster's Proxmox VE objects (the controller's token). [Settings](#pkgprovisionere2e_testgo). Two or more nodes to check the move. |
| `make e2e-management-cluster DIR=<dir>` | Apply the management cluster and check every provider is ready. Check that NetworkPolicies let a pod reach the controller only on its webhook and metrics ports, and a token Job only Proxmox VE's API. Check that Cluster API's and the template build's API tokens hold no more than they need. With `TF_VAR_mtu` at 1450, a pod's MTU is 50 bytes less and it still downloads from Proxmox VE. Destroy and check nothing is left. | a Proxmox VE host, kubectl, jq, curl. `<dir>` is a root configuration applying `management-cluster/`, with `TF_VAR_proxmox_api_token` set. |
| `make e2e-management-cluster-upgrade DIR=<dir>` | Create the management cluster one step behind on Talos, Kubernetes and every provider but the two Talos ones (which have no earlier release), and upgrade it in place to the tested set. Check the same VMs run the new versions, each held-back provider is at its new version within 3 minutes of its manifests being stored, then destroy. | as above, with `<dir>` passing `version_overrides` through |
| `make e2e-workload-cluster CLASS=<class> VERSION=<v> UPGRADE=<v>` | One cluster of a ClusterClass through every check and add-on but Rancher ([steps](#the-workload-cluster-test)). A drain held by a pod disruption budget ends at its timeout, for a worker and for the only control plane. A protected worker's VM is kept, its machine saying why. The upgrade's VMs join the cluster's pool. On RKE2 the upgrade also switches CIS hardening off, which leaves no network policy of the CIS profile and every stored Secret readable. With memoryAdjustment 0, a node's memory is overcommitted. A bridge the controller's token may not see is left out of its list, and a cluster naming it is refused. A replacement worker boots with its time servers blocked and sets its clock from the hypervisor. | a running management cluster (`KUBECONFIG`) set up with etcd restores. The class's VM templates (on Talos of both releases). Go and Node.js for `make build`, which makes the `kubehenge` command it runs. kubectl, jq, curl, openssl, python3, ssh-keygen, and talosctl on Talos. An address of the test machine the cluster's nodes reach (`KUBEHENGE_E2E_OIDC_ADDRESS`). A backup target of the management cluster's served from that address (`KUBEHENGE_E2E_BACKUP_TARGET`, with its CA, certificate and key in `KUBEHENGE_E2E_BACKUP_CA`, `_CERT` and `_KEY`). [Settings](#teste2eworkload-clustersh). |

### The firewall checks

`make e2e-workload-cluster` also checks every class's VMs for the serving-port rules, with tcp/50000 on Talos alone.

The lanes of each distribution's lifecycle test (`rke2-machines`, `k3s-machines`, `kubeadm` and `talos`, each of which applies a management cluster of its own and shares it with no other test) start that management cluster on the providers one release behind: Cluster API with the kubeadm providers, rke2, k3s and the in-cluster IPAM provider. Kubehenge's builds of capmox and the Add-on Provider for Helm stay at the tested set, as their fixes apply only there. Once the lane's cluster is reconciled, `workload-cluster.sh` checks every held-back provider is at its old version, applies the tested set to the management cluster while the cluster runs, and checks that each provider is at its new version, the ones its cluster uses and the ones scaled to zero alike, that each got there within 3 minutes of its manifests ConfigMap being stored, and that the cluster is reconciled again. The steps are "the management cluster runs the held-back providers", "the management cluster upgraded to the tested set with the cluster running" and "the cluster is reconciled after the management cluster's upgrade". The versions and digests held back are in `test/e2e/providers-behind.sh`, which `make e2e-management-cluster-upgrade` shares.

`make e2e-control-plane-ha` runs its cluster behind the class's default firewall and a security group that lets in SSH. It checks that:

- The runner reaches the API and a NodePort, and the kubelet's port is dropped for it.
- Every VM holds the serving-port rules and its load-balancer IPSet.
- A pod reaches a pod on another node.
- A changed firewall source reaches every running VM's IPSet without replacing one.
- An administrator's edits of one VM's firewall are set back within 90 seconds, with no machine replaced: a Kubehenge rule disabled, the VM's firewall switched off, an IPSet entry removed and `firewall=1` taken off `net0`. A rule of the test's own stays.
- A change of `securityGroups` follows in every VM's rules without replacing one.
- With the datacenter firewall off, the cluster gets `FirewallInactive`, which clears once it is back on.
- The ProxmoxCluster is deleted before the Cluster, as a namespace delete can do it.
- Nothing is left, the group included.

### The change-mix test

`make e2e-change-mix` runs only in the nightly run, on a dispatch that names it, or by hand. `test/e2e/ci/change-mix-draw.sh` holds the catalogue of changes and the draw. The catalogue is CIS hardening on, the Headlamp add-on and the Monitoring add-on on, the firewall off, a worker pool scaled up and a second worker pool added, each on every distribution. RKE2 leaves two out, since the runner holds four machines of its least size and not five: CIS hardening, which replaces the control plane and the worker at once, and the pool scaled up, which `rke2-machines` tests. Each but CIS hardening has its reverse, which the test runs after the three, last first. A node image refresh has a test of its own, and no Kubernetes patch upgrade is drawn, as the releases the tests pin hold no newer patch of the cluster's minor.

The seed draws the distribution and the three changes with their order. It is the day number, as in `nightly.sh`, unless `KUBEHENGE_E2E_CHANGE_SEED` sets it, and the test prints it first. Over a few weeks every change meets every distribution it is drawn for. `test/unit/change-mix.sh` tests the draw.

Each change is made as a user makes it, with `kubehenge cluster` or kubectl, and waited for until the Cluster is available, its machines run, its nodes are ready and the health is healthy, within a time limit sized to the change. The test reads the cluster's health from the interface every 15 seconds meanwhile and records every item of warning or error severity and every Warning event. After each change it fails when:

- an item of warning or error severity showed during the change that `test/e2e/change-mix-allow.txt` does not allow (change, section, pattern and a one-line reason),
- the health holds a warning or error once settled, or
- a Warning event keeps firing after that.

A slow etcd disk alone does not keep a change from settling, since the runner's one disk carries every guest's etcd.

The log scan runs before the clusters are deleted, as in every lane.

### The integration test

`make integration` takes these steps:

- Install the providers' chart with the module's values (the module's tests hold the two to the same file) and Kubehenge's chart.
- For each distribution, start its providers for the first cluster and apply its templates once they serve. After the last cluster, remove them and scale the providers to none.
- Take a cluster through Kubehenge's controller (finalizer, credentials owned by the cluster, the add-ons' objects) and delete it. Its faked Proxmox VE objects go only once its last machine is gone.
- Act as the interface's account, which writes and deletes the credentials users type in and no other Secret.

#### Gateway API and Traefik

- Apply the Gateway API release the controller carries. Every CRD is established and the admission policy refuses older and experimental CRDs.
  - Once a Helm release ships one of the CRDs, the controller deletes the policy. The API server then takes an older CRD.
- Find an RKE2 Gateway API chart by its HelmChart, before and after helm-controller's CRD is there, then wait until its release is installed.
- Render the RKE2 and k3s classes' Traefik configuration with its Gateway provider on, with and without the certificates add-on's default certificate.

#### With Cluster API's webhooks

Cluster API's Cluster and ClusterClass webhooks and ClusterClass controller run beside the API server, as the management cluster runs them (`test/integration`). The tests check that:

- every class passes Cluster API's checks
- every CEL rule of every class gives its message, refused and passed, before the class's templates exist and after
- each class's defaults are stored on a cluster made without them, with the rules on changes holding against them
- the interface's requests go through the API server as its own account, for a cluster of every class with every add-on on
- they create it as its form sends it, send changes with their dry-run plans and delete it
- every refusal of the management cluster's (a CEL rule, a schema, Kubehenge's own checks) reaches the user as its reason.

### The appliance test

`make e2e-appliance` takes these steps.

1. Install the appliance from a release archive with `appliance/install.sh`, on a certificate the Proxmox VE cluster's CA signed for its address.
2. Sign in with Proxmox VE users. A wrong password and a user without privileges are refused.
3. In the plain lane, start a setup and cancel it with `kubehenge appliance cancel` once it has made something on Proxmox VE. Set the management cluster up from the interface, which carries on from there. A second setup and an upgrade from the shell are refused while it runs.
4. Offer placement by an HA rule to a cluster creator without `Sys.Audit` on `/`, who sees only the rule's name and nodes. An administrator reads it in full.
5. Create a ConfigMap with the management cluster's admin kubeconfig. With the settings' `apiAuditLog`, Activity lists the creation with its user and the kubeconfig's download with the administrator.
6. Reach the shared Headlamp behind the interface's sign-in.
   - With the settings' `headlampActions` it offers the Helm app catalogue and the Prometheus charts it ships.
   - It refuses a chart from a path on the appliance, a Helm repository over HTTP and a port forward.
7. Log out of a cluster in it as its frontend does, which clears the token cookie, then open the cluster again from the interface's link. The logout is refused to those who do not see the cluster and to a request from another origin or none.
8. Back the management cluster's etcd up into an S3 store served on the node, refused to a user without privileges and, once a passphrase is required, to a wrong one. A scheduled snapshot and one asked for are stored encrypted and listed. In the plain lane, a refused interface token is replaced with `kubehenge appliance reconnect`, which refuses a wrong passphrase. The spec of a paused cluster is written there with its Secrets sealed. It reads as the interface's download does and gives a deleted Secret back.
9. Restore the newer snapshot from the appliance's shell with `kubehenge appliance`, which refuses a wrong passphrase as the interface does. A Secret made since is gone and the ClusterClasses are there.
10. Show the backups, list and take a snapshot and show the upgrades with `kubehenge appliance`. A user without privileges is refused in the interface's words.
11. Switch automatic upgrades of the management cluster on, refused with a wrong passphrase, which makes their Proxmox VE user, holding `Sys.Modify` on `/` and not below it. Switch them off, which removes it, then on again.
12. Have the updater read a release index signed with a key made for the run, served from the S3 store. It upgrades to a release whose interface does not start, rolls that back with the reason, then upgrades to the newer release.
13. In the plain lane, delete one management node's VM. Upgrade the appliance with `install.sh --upgrade`, under the running management cluster, to a release whose interface does not start. It rolls that back with the reason, then upgrades to the newest release and refuses an older one.
14. See that the management cluster runs what the first release applied, and upgrade it to what the newest one carries. That run first makes the deleted VM again. A snapshot is still taken after that.
15. Set a webhook, ntfy and email target with listeners on the node: each takes a test message and, after five minutes, an event. Sign in with a second factor and with an API token, sign out, and compare the set-up page's pickers with Proxmox VE.
16. In the plain lane, look after the appliance with `kubehenge`.
    - An uploaded certificate is served, one that ends within a day is refused, and the installer's comes back.
    - A VM template is listed. The recovery key is rotated, and the stored spec opens with the new one only.
    - The etcd backups take another access key, are switched off and on again, and a k3s release is pinned and unpinned.
    - The state is exported. It is refused beside a management cluster and imported into the appliance emptied of it.
    - The settings are printed, edited and applied again. An older state's apply is refused until it is taken over, and then the added namespace is offered.
17. Remove the management cluster from the interface, refused unconfirmed or with a wrong passphrase. Its automatic upgrades' user goes with it and its etcd backups are switched off.
18. Remove the appliance and check that Proxmox VE is left exactly as it was.

### The appliance upgrade test

`make e2e-appliance-upgrade` takes these steps, in the nightly run only. `test/e2e/ci/run.sh` fetches the published release.

1. Install the latest published release with its own `install.sh`, then check the appliance runs that version. The lane reads its tag at the start and checks the downloads against its `SHA256SUMS`.
2. Set the management cluster up from that release's interface.
3. Record every management cluster VM's ID, SMBIOS UUID and MAC addresses.
4. Upgrade the appliance with `install.sh --upgrade` to the tree under test, built as the published version's next patch (an older release is refused). The interface finds the management cluster again and says it is behind.
5. Upgrade the management cluster from the interface. It is no longer behind.
6. Check the same VM IDs hold the same UUIDs and MAC addresses, with every node and Cluster API provider ready.
7. An AI assistant that does routine work on its own reads the cluster over `/mcp`:
   - It silences one machine and lifts the silence, which the Machine's annotation shows.
   - It asks for a backup of the cluster, which has no backup target, and is offered an etcd snapshot instead.
   - It takes an etcd snapshot, which reaches the store, and gets the link to the cluster's Backups page.
   - It asks to delete the cluster. The person approves, then stops the assistant, and its key is refused.
8. Remove the management cluster and the appliance. Proxmox VE is left exactly as it was.

### What every lane checks after its steps

Each lane that makes a cluster ends with the shared checks of `test/e2e/interface-checks.sh`, read as a signed-in user from the interface's API. Each names what it expected and what it saw: the clusters' verdicts and conditions, Needs-attention, add-ons deployed, Health checks, Templates (node OS, line, used by, hardware), Administration (version, release check without error, management health), Backups and Activity. The workload lanes read the standalone interface, so they skip Templates and Administration. `test/unit/interface-checks.sh` proves each check fails on the fault it names.

Right before it tears its clusters down, each lane (`test/e2e/log-scan.sh`) scans the logs of the clusters it holds (every pod's current and previous containers) and their Warning events, so a passing lane is scanned as fully as a failing one. The appliance lanes scan the appliance's journal again before they remove its container, and the lanes that run `kubehenge serve` scan its log. `test/e2e/ci/scan.sh` then scans what the lane leaves, the appliance's journal and the node journals, and any clusters still up for errors, panics, restarts, OOM kills, failed probes and pods not Ready. `test/e2e/log-allow.txt` (lane, component, pattern and a one-line reason) names the findings that are known. Any other finding fails the lane when it is one of these:

- an error, or a warning event on a cluster, of Kubehenge's own
- a panic or another crash
- an OOM kill
- a second restart of the same container
- a pod not Ready at the end

Any other line of a component that Kubehenge only installs is reported and fails nothing. The `reported` job of a nightly run or a dispatch gathers these lines from every lane in one list, in its summary and in the artifact `e2e-reported`. Read the list after each full run: a line that shows a fault gets a fix.

`KUBEHENGE_E2E_LOG_SCAN` is `fail` by default and in `e2e-try.yml`, except in pull requests. There it is `warn`, so what would fail goes to the job log and summary while the lane goes on. The whole scan is uploaded as `e2e-log-scan-<lane>`. `make rescan RUN=<run id>` matches a run's saved scans against the current allow-list. `test/unit/log-scan.sh` tests it.

The appliance upgrade test also creates an RKE2 cluster on the published release, upgrades the appliance, grows the cluster by a worker, and runs the checks. After the management cluster's upgrade, it waits until the cluster's machines have held settled for two minutes. The control plane's machines and the worker's may each be replaced or kept. The website build asserts that `releases/index.json` verifies with the release key and names the newest release.

### The management grow test

`make e2e-management-grow` takes these steps, in the nightly run only. Each node has 3584 MiB (`TF_VAR_node_memory_mb`), so three nodes are its peak, 3 x 3584 = 10752 MiB.

1. Apply the management cluster with one node address. One node is Ready with one etcd member (talosctl's `get etcdmembers`), and the API answers on the cluster's address. Record the node's VM ID, SMBIOS UUID and MAC addresses, and the Proxmox VE inventory from before the apply. Then set the firewall flag on the node's network card by hand.
2. Apply again with three node addresses. Three nodes are Ready with three etcd members, the API answers on the cluster's address, and the first node's VM keeps its ID, UUID and MAC addresses. Its card keeps the firewall flag, and the node has not restarted. A management cluster does not shrink, so there is no step back.
3. Destroy the management cluster. Proxmox VE's inventory is the one from the start.

### Memory and CPU figures

The workload and Rancher tests print each node's and namespace's memory and the CPU requested of what each node offers. They print it before the add-ons and with every add-on on. The workload test also prints the control plane's memory after each add-on.

The classes' memory figures come from these prints. They cover the add-ons, what a CNI other than the class's own adds to a control plane and the nodes (`kubehenge.dev/addon-memory`, `kubehenge.dev/addon-control-plane-memory`, `kubehenge.dev/cni-control-plane-memory`, `kubehenge.dev/cni-memory` (Calico's pods on a Talos worker) and `kubehenge.dev/node-memory`, [clusters.md](clusters.md#machines)). The workload test gives its nodes the least the figures allow. A figure a new add-on or release outgrows is raised in `charts/kubehenge/templates`.

The CPU and requested memory figures are the requests of the pinned charts and distributions and move with them. They are `kubehenge.dev/addon-cpu`, `kubehenge.dev/node-cpu`, `kubehenge.dev/addon-memory-requests`, `kubehenge.dev/node-memory-requests` and `kubehenge.dev/cni-memory-requests`. A figure that falls behind shows in the requests the tests print. The test's worker then leaves a pod pending.

### The workload cluster test

`make e2e-workload-cluster` takes one cluster through these steps, in this order.

#### Creating and checking the cluster

1. Create a cluster from a ClusterClass:
   - with `KUBEHENGE_E2E_NAMESPACE`, as the interface's account in that one of the interface's namespaces, which the k3s run uses
   - in the `machines` part of that run, through `kubehenge cluster create --from` and `cluster wait --for ready`. `cluster health` then calls the cluster healthy, with every node ready
   - on Talos at the release `KUBEHENGE_E2E_TALOS_VERSION` names, which CI sets by default to the one before the templates' release
   - with its worker at the least memory and cores the class allows with the add-ons the run switches on
   - trusting an OpenID issuer the test serves
   - hardened to the CIS benchmark, unless `KUBEHENGE_E2E_CIS=false`, the classes' default
   - with Pod Security Admission enforcing the restricted level, with every component Kubehenge installs running under it.

   On Talos its talosconfig, read as the interface hands it out, holds an administrator's certificate that reaches every node through Talos's API.
2. Check with kube-bench that a control-plane node and a worker fail none of the benchmark's checks but the documented exceptions (`test/e2e/cis-benchmark.sh`). It is skipped on Talos (kube-bench has no benchmark for it) and on a cluster without the hardening.
3. Check that the issuer's ID tokens sign in with prefixed user and groups, unlike tokens for another audience or from another key. ServiceAccount tokens still work, while requests without credentials reach nothing but the health checks of kubeadm and Talos, again after the upgrade.
4. Check that the `kubernetes` Service and every pod take their addresses from the cluster's ranges.
5. Check that the chosen CNI (`KUBEHENGE_E2E_CNI`, else the distribution's own) runs and enforces a NetworkPolicy, with flannel off beside Cilium or Calico.
6. Check the health page's identity and the logs identity.
   - The health page's identity sees a crash-looping pod as such and reads the API server's readiness. The logs identity reads that pod's last run.
   - Neither may read Secrets, change anything or do the other's work.
7. Check the cluster's own Proxmox VE pool, user and token scope:
   - its nodes are initialised by the cloud controller manager and its control-plane nodes tainted once its worker has joined
   - its `KubehengeReady` condition is true and `MachinesStalled` false.
8. Check that the controller reads every machine's boot log as the interface asks for it.
   - That is cloud-init's output and the journals of cloud-init and the distribution's services, through the guest agent with `VM.GuestAgent.FileRead` alone. On Talos it is the kernel's and Talos services' logs through Talos's API.
   - The support bundle `kubehenge diagnose` writes holds the Cluster and those boot logs, with no Secret and none of the cluster's secrets the test knows.
9. Check that the controller's `/healthz` answers. Its metrics, verified against its CA, refuse a request without credentials and an account without `kubehenge-metrics-reader` and answer one with it.
10. Check that Traefik serves a host name through an Ingress on the API address and every node. It also serves an HTTPRoute through its Gateway on the API address, which the Gateway reports.
11. Check that every object of the Gateway API is held once, then again after the upgrade.
    - One a Helm release's latest revision ships is marked as that release's, shipped by no other and of the release that chart ships.
    - One that no release ships is of Kubehenge's release or newer.
    - The admission policy is there only where a release ships it, or on kubeadm and Talos beside CRDs no release ships.
    - By the upgrade, RKE2's and k3s's own Gateway API chart has to be installed and ship every object.
12. Check that a Service of type `LoadBalancer` answers the test machine on an address from the cluster's load-balancer range.
    - The load balancer is `KUBEHENGE_E2E_LOAD_BALANCER` (MetalLB unless kube-vip) on `KUBEHENGE_E2E_LOAD_BALANCER_ADDRESSES`, on k3s without servicelb beside it.
    - Switch it off again. On k3s servicelb then answers for the Service once the control planes are replaced.
13. Create and delete a persistent volume.
14. On the k3s run (`KUBEHENGE_E2E_VOLUME_SNAPSHOTS`), switch volume snapshots on.
    - The CSI plugin keeps the cluster's token behind the copy proxy. The proxy's configuration has no root@pam or password.
    - The proxy runs from the controller's image under test, which the control-plane nodes pull from `KUBEHENGE_E2E_REGISTRY` meanwhile.
    - The cluster's pool holds stopped holder VMs and its token has `VM.Clone`.
    - A VolumeSnapshot of a volume with data is ready. Restoring it and cloning the volume give the same data, with the three copies in the proxy's log and on the holder VMs.
    - The proxy refuses a copy of a node VM's disk, with a `VolumeCopyFailed` event and nothing left behind.
    - Deleting the snapshot removes its copy from its holder VM. Deleting the claims then leaves no copy or record.
15. Switch volume snapshots off.
    - The proxy stays with `kubehenge-proxmox-proxied`. It answers only the storage configuration read and passes every other call straight to Proxmox VE.
    - The snapshotter sidecar, the proxy's Role, the copies' namespace, the empty holder VMs, the VolumeSnapshotClass and the snapshot controller are gone.

#### Add-ons

1. Switch Headlamp on.
   - Reachable through the API server, it has no rights of its own and lists no pods without a token.
   - With read-only access for everyone it lists them, while its account still neither reads Secrets nor changes anything. Without that access it refuses again.
   - Switch it off.
2. Check the shared Headlamp's sign-in identities. They are made only for clusters in the interface's namespaces (the k3s run's `KUBEHENGE_E2E_NAMESPACE` among them), while their issuer mints tokens for the sign-in account alone.
3. Pod Security Admission refuses a privileged pod. Kyverno, switched on, also refuses it in a namespace labelled privileged, where it is admitted again once Kyverno is off.
4. Switch Istio on and off before monitoring. That keeps the CNI's roll Istio sets off from landing on a worker already carrying the monitoring stack.
   - On, the pods of a namespace enrolled in the mesh are redirected through ztunnel. Once mutual TLS is required, a client outside the namespace is refused while one inside reaches the server, its workload identity in ztunnel's logs.
   - A waypoint for the server's Service, under the restricted level and Kyverno, refuses the path a layer 7 rule names and passes the others. It is removed again.
   - Off, the namespace is taken out of the mesh first. Both clients then reach the server again.
5. Switch monitoring on, then off with its metrics proxies.
   - Every component's job is scraped, each with its server verified.
   - On k3s the controller manager's, scheduler's and kube-proxy's series arrive in the kubelet's. On Talos the controller manager and scheduler are scraped only if the Talos release passes them serving certificates of the cluster CA.
   - The alerts identity reads Alertmanager's alerts and is refused anything else.
6. Switch logs on beside monitoring.
   - Grafana's Loki data source is healthy. Loki refuses a read without credentials.
   - The collector on every node sends a pod's lines, including those of a pod that ends within seconds. It also sends a node's journal and the API server's audit log.
   - On Talos, which keeps no journal, the node's logs are the kubelet's and the kernel's that Talos sends the collector. The audit log comes from `/var/log/audit/kube`.
   - Collecting through the Kubernetes API instead removes the collector's DaemonSet, with a pod's lines arriving once. Collection then returns to every node.
   - Switching monitoring off is refused while logs are on. Logs then go off, with Loki's volume kept.
7. Switch backups on to an S3 store the test serves with SeaweedFS over TLS.
   - The interface's two identities hold only their rights.
   - The schedule makes a backup of a namespace with a Secret and a volume, `kube-system` left out of it. Every object is under the cluster's prefix.
   - Its resources are unreadable without the cluster's SSE-C key. Its volume's data is nowhere in the store in plain text.
8. Restore and delete as the interface does, through its identities.
   - Delete the namespace and a second one of the backup, then restore the first alone with its Secret and the file on its volume.
   - A restore of Secrets alone leaves the cluster's Secret as it is. Its results, read through the link Velero signs (to the target, keyless, unreadable without the SSE-C key), say the Secret was kept.
   - A second backup is deleted from Velero and the store while the first stays.
   - A restore without the volumes' data and ConfigMaps brings back the Secret and the volume's claim, not the pod or the ConfigMap. A pod started on the claim finds a new, empty volume.
   - With the class's target set to No SSE-C, a new backup is readable without a key, and the older backup still restores.
9. Check reading other clusters' backups through kubectl.
   - It is refused for the cluster itself and for a cluster with no keys beside it. A cluster backing up to a second target (`KUBEHENGE_E2E_BACKUP_OTHER_TARGET`) is refused this cluster's backups in the first.
   - It is allowed for a cluster deleted since whose keys are kept. Its backups get a read-only location in Velero with its SSE-C key, with its volumes' data read through the shared Kopia password.
   - The location and its key go once the cluster no longer reads them.
10. Switch certificates on from the cluster's own CA.
    - The CA is kept beside the Cluster, ECDSA P-256, constrained to the cluster's domain and to no address, then copied into the workload cluster.
    - Its default certificate covers the domain and every name one level below it.
    - An Ingress that names no certificate and an HTTPRoute on the Gateway's HTTPS listener are served and verified against that CA.
11. Then take certificates from an ACME server the test runs in the cluster (Pebble, with BIND answering for its challenges).
    - Over DNS-01 it uses the cluster's own DNS credential, an RFC 2136 TSIG key copied into the workload cluster. cert-manager checks its records at BIND alone.
    - The default certificate is issued again from the ACME server. Headlamp at a name it does not cover gets its own, while Grafana at a name it covers gets none.
    - Over HTTP-01 it goes through Traefik's Ingress at names the test gives the virtual IP in the cluster's DNS and BIND. Nothing outside the cluster resolves them.
    - The default certificate, its Secret, the DNS credential and the HTTPS listener are then gone. An Ingress with ingress-shim's default issuer and Headlamp are each served with their own.
12. Switch certificates off. The issuer, the Cluster's `kubehenge.dev/certificates` annotation and cert-manager (once nothing needs it) are gone, with the cluster's CA kept.
13. Switch GitOps on with Flux. It syncs a new commit of a private repository on a Git server inside the cluster, through the deploy key Kubehenge made.
14. Switch GitOps to Argo CD.
    - Flux is uninstalled first, with its CRDs and its copy of the key, while what it synced keeps running.
    - Argo CD, its local admin disabled, syncs a new commit, its application synced and healthy.

#### Upgrade, restore and teardown

1. On Talos, with every add-on on, upgrade every node in place to the release `KUBEHENGE_E2E_TALOS_UPGRADE` names, one at a time and the control plane first.
   - The machines stay the same, each drained and let back, none left cordoned.
   - Each node's kubelet and Talos's API report the new release, which `kubehenge.dev/talos-upgraded` records, with no `kubehenge.dev/talos-upgrade-failed`.
   - New machines still boot the release before until the next Kubernetes upgrade.
   - Every add-on's release is deployed, every workload is ready and every monitoring target is up again.
2. Switch every add-on off at once.
   - Argo CD's CRDs and copy of the key go, while what it synced stays.
   - Velero and its CRDs go, while the backups and the cluster's keys stay.
3. Take an etcd snapshot on request into the same S3 store as the backups.
   - It is the only object in the cluster's `etcd` folder, encrypted with age. A ConfigMap made before it is nowhere in the store in plain text.
   - `kubehenge etcd-snapshot decrypt` decrypts it with the cluster's key to the SHA-256 it was taken with. `etcdutl snapshot status` reads it and finds the ConfigMap.
   - On Talos, whose API does not tell it, it is recorded without a revision.
4. Restore etcd from it through the guest agent, on Talos through the Talos API.
   - The cluster is available again with the ConfigMap made before the snapshot back and one made after it gone.
   - An object made after the restore has a resource version past 1,000,000,000, as etcd's revision moved on.
   - Beside it the store holds only the snapshot the restore took first, encrypted and holding the later ConfigMap.
   - On Talos the control-plane machines are the same afterwards, each a voting member of the restored etcd again.
   - In the `etcd` part the bucket has versioning and object lock. A third snapshot prunes the oldest without an error. The pruned one is behind a delete marker, its version reads back and cannot be deleted.
5. On RKE2 and k3s, switch the distribution's own upload on.
   - The Secret `kubehenge-etcd-s3` in `kube-system` verifies the store's certificate, with the control planes replaced.
   - A snapshot the server takes itself is found in the cluster's `<distribution>-etcd` folder.
   - Switching it off with the snapshots removes the Secret and replaces the control planes again.
   - In the lanes with backups, the `kubehenge` command and the web page's routes then take, list, download and plan the restore of an etcd snapshot and defragment etcd. They back up and restore a namespace, change the backup schedule and delete the backup.
6. Scale workers to two and back.
   - First, add a registry mirror to the running cluster. It replaces every node, and a new pod pulls its image through it. Behind a proxy a proxy exception is added with it, which every node but Talos's then holds. The add-on part that runs behind a proxy does this too.
   - On the k3s run it goes through the interface with `kubehenge cluster`, signed in with a Proxmox VE API token. It lists the cluster, fetches its kubeconfig and scales the pool to two.
   - A worker is cordoned and uncordoned, rebooted and still the same machine, replaced and deleted with its pool one smaller.
   - The same run then reads the cluster's health, events, a pod's log, a boot log and the support bundle. It silences, keeps a machine marked for replacement, stores and deletes a credential, checks the exported spec and reads the cluster's activity. It switches Headlamp on and off with `cluster addon`, and sees it run and go.
   - Nothing may restart meanwhile, the control planes' distribution service included. The rebooted worker is the one replaced, which takes its restarts with it.
7. Upgrade by one minor version.
   - On kubeadm the controller does it by itself. With minor upgrades and a closed maintenance window nothing changes. Once the window opens it moves to the new version and records that on the cluster (`kubehenge.dev/auto-upgraded`). The window is in a time zone other than UTC.
   - In the `machines` part of the k3s run, `cluster upgrade` without `--yes` refuses a webhook that fails closed with no backend, and `cluster accept-upgrade` records it. `cluster upgrade --yes` then warns of the single control plane, and `cluster wait --for upgraded` sees it through.
   - On RKE2 and k3s the old servers refuse the first new server until its cloud-init has ended. Its first start fails and the roll survives it.
   - On Talos the new machines are cloned from the template of the release the nodes were upgraded to and need no upgrade in place.
   - The worker pool replaces its machine without an extra one, so no fifth VM runs beside the rolling control plane. On k3s, whose workers are small, it keeps the default and adds one first.
8. Check that every node runs the cluster's node OS (`KUBEHENGE_E2E_NODE_OS`, else the class's default), with SELinux enforcing, `/usr` read-only and no denial in its logs. Talos is skipped.
   - A FIPS node OS (`rocky-10-fips`, on RKE2 with canal) boots every node with `fips=1`.
   - Each of its nodes reads `fips_enabled` as 1, holds the `FIPS` policy and `fips.so` and runs `rke2`, `kubelet` and `containerd` as BoringCrypto builds.
9. Replace a stopped worker, delete the cluster and check nothing is left.
   - In the `machines` part of the k3s run the delete is `cluster delete --yes`, waited for with `cluster wait --for deleted`.

#### Running part of it

`KUBEHENGE_E2E_PART` runs part of the test, for a machine whose memory holds the guests of only one part. CI runs each class's test this way, one part per machine.

- `lifecycle` (the `kubeadm`, `rke2`, `k3s` and `talos` tests) sizes the nodes at the least the class allows with the add-ons a cluster starts with, the load balancer and Rancher's agent. It switches on no other add-on.
- `etcd` (`rke2-etcd`, `k3s-etcd`) is the first half of RKE2's and k3s's `lifecycle`: the snapshot, restore and own upload.
- `machines` (`rke2-machines`, `k3s-machines`) is the second: the load balancer off, the added registry mirror, scaling, the upgrade and the paused, expiring and dead workers, and a worker the management cluster forgot (its object deleted while the VM runs), whose address a new machine is refused until the VM is destroyed.

##### The add-on parts

- `addons-a` (`kubeadm-addons-a` and so on) sizes the nodes for Headlamp, monitoring, logs and certificates, and switches those on. Logs read Loki through monitoring's Grafana, while the certificates serve Headlamp and Grafana.
- On k3s, `addons-b` does the same for Kyverno, Istio, backups and GitOps.
- kubeadm's and Talos's control planes grow more with those four, more still on a CNI other than the class's default. There `addons-b` has Kyverno and backups while `addons-c` has Istio and GitOps.
- RKE2's least worker of 4 GiB leaves its control plane the least room. There `addons-b` has Kyverno, `addons-c` Istio and backups, `addons-d` GitOps.

The add-on parts leave out the steps that replace a machine. Those are RKE2's and k3s's own upload, the load balancer off, scaling, the upgrade and the dead worker. The part behind a proxy still adds the registry mirror and proxy exception, which replaces its machines. Every part but `machines` runs the etcd snapshot and restore. Every part checks SELinux at its end and on Talos runs the upgrade in place.

## Settings

Each test reads its settings from the environment. A table lists a variable, what it means and its default. Where the default says required, the test stops without it.

### Shared settings

The tests that create a cluster on a running management cluster read these. A table below lists them again only where its default differs.

| Variable | Meaning | Default |
| --- | --- | --- |
| `KUBECONFIG` | The management cluster's kubeconfig. | Required |
| `KUBEHENGE_PROXMOX_URL` | The Proxmox VE API's address. | Required |
| `KUBEHENGE_PROXMOX_TOKEN` | An API token, `user@realm!name=secret`, with rights to inspect everything. Some tests need more, as their sections say. | Required |
| `KUBEHENGE_PROXMOX_CA` | The API's CA file, when the system does not trust it. | The system's trust |
| `KUBEHENGE_E2E_BRIDGE` | The bridge the nodes' network card joins. | Required |
| `KUBEHENGE_E2E_PREFIX` | The prefix length of the nodes' network. | Required |
| `KUBEHENGE_E2E_GATEWAY` | The nodes' gateway. | Required |
| `KUBEHENGE_E2E_DNS` | The nodes' name servers, comma-separated. | Required |
| `KUBEHENGE_E2E_STORAGE` | The storage for the nodes' disks. | Required |
| `KUBEHENGE_E2E_REGISTRY` | A plain-HTTP registry holding the controller image under test, pushed there by its `ghcr.io` path. Every cluster's nodes pull `ghcr.io` images from it first. | Unset |
| `KUBEHENGE_E2E_WEBHOOK_WAIT` | Seconds to retry a call an admission webhook refuses because it is not up yet. | 300 |
| `KUBEHENGE_E2E_MEASURE_TIMEOUT` | Seconds to wait for a memory figure before printing that it is unavailable. | 120 |
| `KUBEHENGE_E2E_MEASURE_EVERY` | Seconds between two reads of a memory figure. | 10 |
| `KUBEHENGE_E2E_S3_STOP_TIMEOUT` | Seconds the test's S3 store gets to stop before it is killed. | 30 |
| `KUBEHENGE_E2E_KEEP` | A folder where the tests that set up a management cluster keep its kubeconfig and talosconfig. | Unset, none kept |

### `test/e2e/workload-cluster.sh`

Also the [shared settings](#shared-settings), and the [backup store](#teste2ebackupssh).

```sh
test/e2e/workload-cluster.sh <ClusterClass> <version> <upgrade version>
```

| Variable | Meaning | Default |
| --- | --- | --- |
| `KUBEHENGE_E2E_ADDRESSES` | The nodes' addresses, as comma-separated ranges or networks. | Required |
| `KUBEHENGE_E2E_ENDPOINT` | The control plane's virtual IP. | Required |
| `KUBEHENGE_E2E_LOAD_BALANCER_ADDRESSES` | Unused addresses on the nodes' network for load balancers, comma-separated. The machine running the test reaches them. | Required |
| `KUBEHENGE_E2E_LOAD_BALANCER` | The load balancer, `metallb` or `kube-vip`. | `metallb` |
| `KUBEHENGE_E2E_CONTROL_PLANE_MEMORY` | The control plane's memory in MiB. | The least the class allows with the add-ons |
| `KUBEHENGE_E2E_WORKER_MEMORY` | A worker's memory in MiB. | The least the class allows with the add-ons |
| `KUBEHENGE_E2E_CONTROL_PLANE_CORES` | The control plane's cores. | 2 |
| `KUBEHENGE_E2E_WORKER_CORES` | A worker's cores. | The least the class allows with the add-ons |
| `KUBEHENGE_E2E_RESTARTS` | `report` prints the restarts while every add-on is on instead of failing. For a host whose KVM lacks pause-loop exiting, where guests that outnumber its CPUs starve each other. | `fail` |
| `KUBEHENGE_E2E_NODE_OS` | The nodes' operating system as one word, such as `rocky-10`, whose template has to exist. A `-fips` suffix, as in `rocky-10-fips` (RKE2 on canal alone), runs FIPS mode and checks each node's kernel, policy and RKE2's BoringCrypto binaries. Talos takes none. | The class's default |
| `KUBEHENGE_E2E_IP_FAMILIES` | `IPv4,IPv6` or `IPv6,IPv4`, the first being primary. Makes the cluster dual-stack and checks that nodes, pods, Services and load balancers hold both. | Unset, IPv4 only |
| `KUBEHENGE_E2E_IPV6_PREFIX` | With `IP_FAMILIES`: the IPv6 prefix length of the nodes' network. | Required with `IP_FAMILIES` |
| `KUBEHENGE_E2E_IPV6_GATEWAY` | With `IP_FAMILIES`: the IPv6 gateway. | Required with `IP_FAMILIES` |
| `KUBEHENGE_E2E_IPV6_DNS` | With `IP_FAMILIES`: the IPv6 name servers. | Required with `IP_FAMILIES` |
| `KUBEHENGE_E2E_IPV6_ENDPOINT` | The control plane's virtual IP when IPv6 is first. | Unset |
| `KUBEHENGE_E2E_IPV6_ADDRESSES` | With `IP_FAMILIES`: the nodes' IPv6 addresses. | Required with `IP_FAMILIES` |
| `KUBEHENGE_E2E_IPV6_LOAD_BALANCER_ADDRESSES` | With `IP_FAMILIES`: unused IPv6 addresses for load balancers. | Required with `IP_FAMILIES` |
| `KUBEHENGE_E2E_CIS` | `false` creates the cluster without CIS hardening and leaves out the benchmark. | `true` |
| `KUBEHENGE_E2E_CNI` | The CNI. kubeadm requires it. | The class's default |
| `KUBEHENGE_E2E_PODS` | The cluster's pod range. It must not overlap the nodes' network. | The distribution's default |
| `KUBEHENGE_E2E_SERVICES` | The cluster's service range. It must not overlap the nodes' network. | The distribution's default |
| `KUBEHENGE_E2E_OIDC_ADDRESS` | An IPv4 address of the machine running the test that the nodes reach. The test serves an OpenID issuer there, which the cluster trusts. Needs openssl, python3 and ssh-keygen. | Required |
| `KUBEHENGE_E2E_OIDC_PORT` | The issuer's port. | 8943 |
| `KUBEHENGE_E2E_LOCAL_STORAGE` | One of the management cluster's storages, on which an extra StorageClass gets a volume. | Unset |
| `KUBEHENGE_E2E_BACKUP_OTHER_TARGET` | Another backup target of the management cluster's, which nothing backs up to. Checks that a cluster backing up there may not read this cluster's backups. With it as the second target, the test restores from it with the first one unreachable. Its bucket is on the same S3 gateway. | Unset |
| `KUBEHENGE_E2E_HA_GROUPS` | `1` checks the cloud controller manager's HA group labels, switches them off and on again, and makes and removes an HA node-affinity rule over every node. Needs Proxmox VE 9. | Unset |
| `KUBEHENGE_E2E_NAMESPACE` | One of the namespaces the management cluster's `extra_cluster_namespaces` gives the web interface. The cluster is made there with the interface's own account and the namespace stays. With the management cluster's `headlamp_sign_in`, the cluster gets the shared Headlamp's sign-in identities there. | Unset, a namespace of its own, made and deleted with the cluster |
| `KUBEHENGE_E2E_VOLUME_SNAPSHOTS` | `1` switches volume snapshots on, snapshots a volume with data, restores it into a new one, clones it, checks the data in both, checks the proxy refuses a copy of a volume that is not the cluster's and that a deleted snapshot's copy leaves its holder VM, then switches them off. Needs a `STORAGE` local to each node. | Unset |
| `KUBEHENGE_E2E_UNSEEN_BRIDGE` | The name of a bridge that does not exist. The test adds it to a node without applying it, checks that the controller's token is not shown it and that a cluster naming it is refused, and reverts it. | Unset |
| `KUBEHENGE_E2E_NTP_BLOCK` | A command that drops the nodes' time server traffic. The dead worker's replacement boots and joins while it is dropped. | Unset |
| `KUBEHENGE_E2E_NTP_UNBLOCK` | A command that lets that traffic through again. | Unset |
| `KUBEHENGE_E2E_BOOTSTRAP_STORAGE` | The storage the test's bootstrap files go on. | `local` |
| `KUBEHENGE_E2E_RELEASE_MIRROR` | A mirror for the nodes' release downloads, a JSON object with its `url`. The test checks the control plane downloads from it. | Unset |
| `KUBEHENGE_E2E_TALOS_VERSION` | For `kubehenge-talos`: the Talos release the cluster starts on. Its template has to be in the template pool. | Required for Talos |
| `KUBEHENGE_E2E_TALOS_UPGRADE` | For `kubehenge-talos`: a newer Talos release the nodes are upgraded to in place. Its template has to be in the template pool. | Required for Talos |
| `KUBEHENGE_E2E_MANAGEMENT_DIR` | The root configuration the management cluster was applied from, with the providers held back. Once the cluster is reconciled, the test applies the tested set there with the cluster running and checks the providers are at it. It runs in the environment of the first apply. | Unset |
| `KUBEHENGE_E2E_PART` | Runs part of the test: `lifecycle`, `addons-a`, `addons-b`, `addons-c` (not k3s), `addons-d` (RKE2), `etcd` or `machines` (RKE2 and k3s). See [running part of it](#running-part-of-it). | `all` |

### `test/e2e/backups.sh`

Sourced by the tests that switch backups on. The test serves SeaweedFS's S3 gateway on this machine for a backup target of the management cluster.

| Variable | Meaning | Default |
| --- | --- | --- |
| `KUBEHENGE_E2E_BACKUP_TARGET` | The name of a backup target of the management cluster whose endpoint is on this machine, at an `https://` address the nodes reach. | Required |
| `KUBEHENGE_E2E_BACKUP_CERT` | The certificate the S3 gateway serves. | Required |
| `KUBEHENGE_E2E_BACKUP_KEY` | The certificate's key. | Required |
| `KUBEHENGE_E2E_BACKUP_CA` | The target's CA, which signed the certificate. | Required |

### `test/e2e/rancher.sh`

Also the [shared settings](#shared-settings).

| Variable | Meaning | Default |
| --- | --- | --- |
| `KUBEHENGE_E2E_RANCHER_ADDRESSES` | Rancher's cluster's node addresses. | Required |
| `KUBEHENGE_E2E_RANCHER_ENDPOINT` | Rancher's cluster's virtual IP. | Required |
| `KUBEHENGE_E2E_DOWNSTREAM_ADDRESSES` | The registered cluster's node addresses. | Required |
| `KUBEHENGE_E2E_DOWNSTREAM_ENDPOINT` | The registered cluster's virtual IP. | Required |
| `KUBEHENGE_E2E_RANCHER_VERSION` | The k3s version of Rancher's cluster. It lies within the Kubernetes versions the installed Rancher runs on. | Required |
| `KUBEHENGE_E2E_DOWNSTREAM_VERSION` | The k3s version of the registered cluster, within the same range. | Required |
| `KUBEHENGE_E2E_BLOCKED_VERSION` | A version beyond what Rancher runs on, which the Rancher cluster must refuse. | Required |
| `KUBEHENGE_E2E_RANCHER_HOSTNAME` | Rancher's name. The test resolves it to Rancher's cluster's virtual IP on this machine and in the registered cluster, so no DNS record is needed. | `rancher.kubehenge.test` |
| `KUBEHENGE_E2E_RANCHER_CORES` | Cores of Rancher's node. | 4 |
| `KUBEHENGE_E2E_RANCHER_MEMORY` | Memory of Rancher's node in MiB. | 5120 |
| `KUBEHENGE_E2E_DOWNSTREAM_CORES` | Cores of the registered cluster's node. | 3 |
| `KUBEHENGE_E2E_DOWNSTREAM_MEMORY` | Memory of the registered cluster's node in MiB. | 5120 |

### `test/e2e/cluster-mesh.sh`

Also the [shared settings](#shared-settings) and the [backup store](#teste2ebackupssh).

| Variable | Meaning | Default |
| --- | --- | --- |
| `KUBEHENGE_E2E_EAST_ADDRESSES` | The first cluster's node addresses. | Required |
| `KUBEHENGE_E2E_EAST_ENDPOINT` | The first cluster's virtual IP. | Required |
| `KUBEHENGE_E2E_WEST_ADDRESSES` | The second cluster's node addresses. | Required |
| `KUBEHENGE_E2E_WEST_ENDPOINT` | The second cluster's virtual IP. | Required |
| `KUBEHENGE_E2E_VERSION` | The k3s version of both clusters. | Required |
| `KUBEHENGE_E2E_CORES` | Cores of each node. | 3 |
| `KUBEHENGE_E2E_MEMORY` | Memory of each node in MiB. | 5120 |

### `test/e2e/services.sh`

| Variable | Meaning | Default |
| --- | --- | --- |
| `KUBECONFIG` | The management cluster | required |
| `KUBEHENGE_E2E_BRIDGE`, `_PREFIX`, `_GATEWAY`, `_DNS` | The node network | required |
| `KUBEHENGE_E2E_STORAGE` | Storage for the node's disk | required |
| `KUBEHENGE_E2E_ADDRESSES` | Node addresses | required |
| `KUBEHENGE_E2E_ENDPOINT` | The API address, which also serves the registry | required |
| `KUBEHENGE_E2E_VERSION`, `KUBEHENGE_E2E_TALOS_VERSION` | Kubernetes and Talos releases | required |

### `test/e2e/services-metrics.sh`

The settings of `test/e2e/services.sh`, and a second cluster's:

| Variable | Meaning | Default |
| --- | --- | --- |
| `KUBEHENGE_E2E_CLIENT_ADDRESSES` | The second cluster's node addresses | required |
| `KUBEHENGE_E2E_CLIENT_ENDPOINT` | The second cluster's API address | required |

### `test/e2e/services-argocd.sh`

The settings of [services.sh](#teste2eservicessh), and:

| Variable | Meaning | Default |
| --- | --- | --- |
| `KUBEHENGE_E2E_CLIENT_ADDRESSES`, `_ENDPOINT` | The second cluster's node addresses and API address | required |

### `test/e2e/autoscaler.sh`

Also the [shared settings](#shared-settings).

| Variable | Meaning | Default |
| --- | --- | --- |
| `KUBEHENGE_E2E_ADDRESSES` | The cluster's node addresses, four. | Required |
| `KUBEHENGE_E2E_ENDPOINT` | The cluster's virtual IP. | Required |
| `KUBEHENGE_E2E_VERSION` | The k3s version. | Required |
| `KUBEHENGE_E2E_CONTROL_PLANE_CORES` | The control plane's cores. Each worker has 2. | 3 |
| `KUBEHENGE_E2E_CONTROL_PLANE_MEMORY` | The control plane's memory in MiB, the least of a control plane without workers, which it becomes once autoscaling is off. Each worker has 2048. | 5120 |

### `test/e2e/control-plane-ha.sh`

Also the [shared settings](#shared-settings). The token also needs the right to stop one of the cluster's VMs, standing in for a server that dies.

| Variable | Meaning | Default |
| --- | --- | --- |
| `KUBEHENGE_E2E_ADDRESSES` | The cluster's node addresses, at least six: three servers, a fourth while one is replaced, and a worker. | Required |
| `KUBEHENGE_E2E_ENDPOINT` | The cluster's virtual IP. | Required |
| `KUBEHENGE_E2E_VERSION` | The k3s version. | Required |
| `KUBEHENGE_E2E_CONTROL_PLANE_CORES` | Each server's cores. Each has the class's least memory, 4096 MiB. The worker has 2 cores and 1024 MiB. | 2 |

### `test/e2e/change-mix.sh`

Also the [shared settings](#shared-settings).

| Variable | Meaning | Default |
| --- | --- | --- |
| `KUBEHENGE_E2E_ADDRESSES` | The cluster's node addresses, four. | Required |
| `KUBEHENGE_E2E_ENDPOINT` | The cluster's virtual IP. | Required |
| `KUBEHENGE_E2E_VERSION` | The Kubernetes version of the drawn distribution. | Required |
| `KUBEHENGE_E2E_TALOS_VERSION` | The Talos release, when Talos is drawn. | Required for Talos |
| `KUBEHENGE_E2E_CONTROL_PLANE_CORES` | The control plane's cores. | 2 |
| `KUBEHENGE_E2E_NAMESPACE` | A namespace the web interface manages, where the cluster is made with the interface's own account. | `e2e-team` |
| `KUBEHENGE_E2E_CHANGE_SEED` | A whole number that draws the distribution, the changes and their order. | Days since 1970 (UTC) |
| `KUBEHENGE_E2E_CHANGE_MIX_ALLOW` | The file of health items allowed during a change. | `test/e2e/change-mix-allow.txt` |
| `KUBEHENGE_E2E_RELEASE_MIRROR` | As for the [workload cluster test](#teste2eworkload-clustersh). | Unset |

### `test/e2e/two-nodes.sh`

Also the [shared settings](#shared-settings). It does not read `KUBEHENGE_E2E_STORAGE`, since the cluster's disks go on the shared storage.

| Variable | Meaning | Default |
| --- | --- | --- |
| `KUBEHENGE_E2E_ADDRESSES` | The cluster's node addresses, at least four. | Required |
| `KUBEHENGE_E2E_ENDPOINT` | The cluster's virtual IP. | Required |
| `KUBEHENGE_E2E_VERSION` | The k3s version. | Required |
| `KUBEHENGE_E2E_NODES` | The two nodes' names, comma-separated, the management cluster's first. | Required |
| `KUBEHENGE_E2E_SHARED_STORAGE` | A storage both nodes share, holding the k3s template. | Required |
| `KUBEHENGE_E2E_DOWN` | A command that takes the second node out of the Proxmox VE cluster, the first keeping quorum on its own. | Required |
| `KUBEHENGE_E2E_UP` | A command that brings the second node back. A cluster is deleted only with every node online, where its node-local volumes may be left. | Required |
| `KUBEHENGE_E2E_API_DOWN` | A command that leaves the first node's API not answering the guests and the test, the second node's and the cluster's membership kept. | Required |
| `KUBEHENGE_E2E_API_UP` | A command that undoes `API_DOWN`. | Required |
| `KUBEHENGE_E2E_API_FALLBACK_URL` | The second node's API address, which the test reads Proxmox VE at meanwhile. The management cluster was applied with it as a fallback. | Required |
| `KUBEHENGE_E2E_VNET` | A VNet of a zone on the second node alone, listed in the management cluster's `workload_bridges`. | Required |
| `KUBEHENGE_E2E_LOCAL_STORAGE` | A storage each node has of its own. | `local` |
| `KUBEHENGE_E2E_CONTROL_PLANE_CORES` | The control plane's cores. | 2 |

### `test/e2e/node-image-refresh.sh`

Also the [shared settings](#shared-settings). The management cluster has its template refresh on with no soak, and k3s's template on the default node OS built once.

| Variable | Meaning | Default |
| --- | --- | --- |
| `KUBEHENGE_E2E_ADDRESSES` | The cluster's node addresses. | Required |
| `KUBEHENGE_E2E_ENDPOINT` | The cluster's virtual IP. | Required |
| `KUBEHENGE_E2E_VERSION` | The k3s version. | Required |
| `KUBEHENGE_E2E_CORES` | The node's cores. | 3 |
| `KUBEHENGE_E2E_MEMORY` | The node's memory in MiB. | 5120 |
| `KUBEHENGE_E2E_POOL` | The template pool. | `kubehenge-templates` |
| `KUBEHENGE_E2E_ROCKY_TEMPLATE` | A command that makes k3s's template on Rocky Linux 10 once the refresh's runs are done, for a pool that lacks it until then. | Unset, the template exists already |

### `test/e2e/appliance.sh`

Runs as root on the Proxmox VE node and needs jq and tmux. The releases are archives `make dist` built with three rising versions and `RELEASE_PUBLIC_KEYS` set to the public half of the key in `KUBEHENGE_E2E_RELEASE_KEY`. The settings are a JSON file of the management cluster's settings, as the interface's setup sends them, with `offerHARules` and `apiAuditLog` on, `headlampActions` unset and the default workload pool. A failed run leaves the appliance and what it set up, to look at. Remove them as [uninstalling](uninstalling.md) says before running it again.

```sh
test/e2e/appliance.sh <release> <newer release> <newest release> <settings>
```

| Variable | Meaning | Default |
| --- | --- | --- |
| `KUBEHENGE_E2E_RELEASE_KEY` | The Ed25519 key `kubehenge release keygen` wrote, which signs the index the test serves the appliance's updater. | Required |
| `KUBEHENGE_E2E_APPLIANCE_ID` | The appliance container's ID. | Required |
| `KUBEHENGE_E2E_APPLIANCE_ADDRESS` | The appliance's address with its prefix length. | Required |
| `KUBEHENGE_E2E_GATEWAY` | The appliance's gateway. | Required |
| `KUBEHENGE_E2E_DNS` | The appliance's name servers. | Required |
| `KUBEHENGE_E2E_BRIDGE` | The bridge the appliance joins. | `vmbr0` |
| `KUBEHENGE_E2E_STORAGE` | The storage for the appliance's disk. | Unset, the installer's choice |
| `KUBEHENGE_E2E_S3_ADDRESS` | An address of the node's that the appliance reaches, where the test serves the S3 store. | Required |
| `KUBEHENGE_E2E_RECREATE` | `bucket` loses every management VM and recreates the cluster from the bucket's snapshot. `volume` recovers it from the backup volume. | Unset |
| `KUBEHENGE_E2E_DEAD_HOST` | Set where a second node has joined and three management nodes run on the first. The test moves one of them to the second, loses that node and replaces the management node on it. | Unset |
| `KUBEHENGE_E2E_EGRESS` | The kind of TLS inspection or proxy the guests are behind, as [`test/e2e/ci/egress.sh`](#teste2eci) names it. | Unset |
| `KUBEHENGE_E2E_SITE_CA_LATER` | The Site CA file for a setup that first fails without it and then finishes with it. | Unset |
| `KUBEHENGE_E2E_STORE_CA` | A copy of the inspection root for the appliance's trust store. | Required with `SITE_CA_LATER` |

### `test/e2e/appliance-upgrade.sh`

Runs as root on the Proxmox VE node and needs jq. `<published release>` is the latest published archive, whose sum was checked against the release's `SHA256SUMS`, and `<published install.sh>` the installer published beside it. `<release>` is the archive `make dist` built from the tree under test, with a version above the published one. The settings are a JSON file the published release's interface accepts. It refuses a field it does not know. A failed run leaves the appliance and what it set up, to look at. Remove them as [uninstalling](uninstalling.md) says before running it again.

```sh
test/e2e/appliance-upgrade.sh <published install.sh> <published release> <release> <settings>
```

| Variable | Meaning | Default |
| --- | --- | --- |
| `KUBEHENGE_E2E_CONTROLLER_IMAGE` | The controller image of the tree under test, which the upgrade's apply names because no release publishes it. | Required |
| `KUBEHENGE_E2E_APPLIANCE_ID` | The appliance container's ID. | Required |
| `KUBEHENGE_E2E_APPLIANCE_ADDRESS` | The appliance's address with its prefix length. | Required |
| `KUBEHENGE_E2E_GATEWAY` | The gateway of the appliance and of the cluster that runs across the upgrade. | Required |
| `KUBEHENGE_E2E_DNS` | The name servers of both. | Required |
| `KUBEHENGE_E2E_NODE` | The node the user's cluster runs on. | Required |
| `KUBEHENGE_E2E_ADDRESS` | The address of the cluster's first node. | Required |
| `KUBEHENGE_E2E_ADDRESSES` | The cluster's node addresses. | Required |
| `KUBEHENGE_E2E_ENDPOINT` | The cluster's virtual IP. | Required |
| `KUBEHENGE_E2E_PREFIX` | The prefix length of the cluster's network. | Required |
| `KUBEHENGE_E2E_FROM` | The Kubernetes version of the RKE2 cluster, without the `+rke2r1` suffix. | A pinned release |
| `KUBEHENGE_E2E_BRIDGE` | The bridge of the appliance and the cluster. | `vmbr0` |
| `KUBEHENGE_E2E_STORAGE` | The storage for the appliance's disk and the cluster's disks. | `local` for the cluster, the installer's choice for the appliance |

### `test/e2e/management-cluster.sh`

`<directory>` is a Terraform or OpenTofu root configuration that applies `management-cluster/` and passes on its `kubeconfig` and `proxmox_objects` outputs. A command after the directory runs once the checks pass and before the destroy, with `KUBECONFIG` set to the management cluster's. The test fails if it fails, and what it creates has to be gone for the check after the destroy to pass.

```sh
test/e2e/management-cluster.sh <directory> [command...]
```

| Variable | Meaning | Default |
| --- | --- | --- |
| `TF_VAR_proxmox_api_token` | The API token. It also inspects Proxmox VE after the destroy. | Required |
| `KUBEHENGE_PROXMOX_CA` | The API's CA file, when the system does not trust it. | The system's trust |
| `TOFU` | The OpenTofu or Terraform binary. | `tofu` |

### `test/e2e/management-cluster-upgrade.sh`

`<directory>` is as for `management-cluster.sh`, and must pass `version_overrides`, `provider_images` and `provider_manifests` through to `management-cluster/` from `TF_VAR_version_overrides`, `TF_VAR_provider_images` and `TF_VAR_provider_manifests`. The test sets those three itself. It reads the settings of `management-cluster.sh`.

```sh
test/e2e/management-cluster-upgrade.sh <directory>
```

### `test/e2e/management-grow.sh`

`<directory>` is as for `management-cluster.sh`, and must pass `node_count` and `node_memory_mb` through to `management-cluster/` from `TF_VAR_node_count` and `TF_VAR_node_memory_mb`. Needs jq and talosctl. The peak is three nodes of 3584 MiB, 10752 MiB.

```sh
test/e2e/management-grow.sh <directory>
```

| Variable | Meaning | Default |
| --- | --- | --- |
| `TF_VAR_proxmox_endpoint` | The Proxmox VE API's address. | Required |
| `TF_VAR_proxmox_api_token` | The API token. | Required |
| `TF_VAR_node_memory_mb` | Each node's memory in MiB. | 3584 |
| `KUBEHENGE_PROXMOX_CA` | The API's CA file, when the system does not trust it. | The system's trust |
| `TOFU` | The OpenTofu or Terraform binary. | `tofu` |

### `test/e2e/interface-checks.sh`

Read by every test that checks what a signed-in user sees through the interface's own API.

| Variable | Meaning | Default |
| --- | --- | --- |
| `KUBEHENGE_E2E_ATTENTION_OK` | An extended regular expression. Needs-attention items whose text matches it are ones the test caused on purpose. | Matches none |
| `KUBEHENGE_E2E_ACTIVITY` | Words of Activity entries the test's own actions made, separated by vertical bars. Each must appear in the feed. | Unset, none |
| `KUBEHENGE_E2E_APPLIANCE_PAGES` | `false` where the interface has no Templates or Administration pages, as in the standalone `kubehenge serve`. | `true` |

### `test/e2e/log-scan.sh`

Read by every test that scans its clusters' logs and events. Findings not in `test/e2e/log-allow.txt` fail the test.

| Variable | Meaning | Default |
| --- | --- | --- |
| `KUBEHENGE_E2E_LOG_SCAN` | `warn` shows the findings and the job summary and lets the run go on. | `fail` |
| `KUBEHENGE_E2E_SCAN_FILE` | Where the whole scan goes. The grouped findings go beside it, without `.txt` plus `.grouped`. | `log-scan-<lane>.txt` in `SCAN_DIR` |
| `KUBEHENGE_E2E_SCAN_DIR` | The folder of the scan file. | A folder in the test's work directory |
| `KUBEHENGE_E2E_LOG_ALLOW` | The allow-list. One entry per line: lane, component, pattern and reason, split by vertical bars. The lane and component are shell globs and the pattern is an extended regular expression matched against `kind: text`. | `test/e2e/log-allow.txt` |

### `pkg/templates/e2e_test.go`

The test of the templates, run by `make e2e-templates`.

```sh
go test -tags e2e -timeout 3h ./pkg/templates/
```

| Variable | Meaning | Default |
| --- | --- | --- |
| `KUBEHENGE_PROXMOX_URL` | The Proxmox VE API's address. | Required |
| `KUBEHENGE_PROXMOX_TOKEN` | An API token with rights to build templates. | Required |
| `KUBEHENGE_PROXMOX_CA` | The API's CA file, when the system does not trust it. | The system's trust |
| `KUBEHENGE_E2E_NODE` | The node that builds and boots them. | Required |
| `KUBEHENGE_E2E_STORAGE` | The storage for the disks. | `local-lvm` |
| `KUBEHENGE_E2E_IMPORT_STORAGE` | The storage that holds downloaded images. | `local` |
| `KUBEHENGE_E2E_POOL` | The resource pool the VMs go in. | Unset |
| `KUBEHENGE_E2E_BRIDGE` | The bridge of the VMs. | `vmbr0` |
| `KUBEHENGE_E2E_ADDRESS` | An address with its prefix length for the VMs that bake and boot images. Set it where the bridge has no DHCP. | Unset, DHCP |
| `KUBEHENGE_E2E_GATEWAY` | The gateway, with `ADDRESS`. | Required with `ADDRESS` |
| `KUBEHENGE_E2E_DNS` | Name servers, comma-separated, with `ADDRESS`. | Required with `ADDRESS` |
| `KUBEHENGE_E2E_KUBERNETES_VERSION` | The version of the kubeadm templates. | A release the test pins |
| `KUBEHENGE_E2E_TEMPLATES_PART` | Runs one part: `talos`, `os-a` or `os-b`, the first or second half of the node OSes. | Unset, all |

### `pkg/appliance/e2e_test.go`

The test of the interface's kubeconfig, run by `make e2e-interface`.

| Variable | Meaning | Default |
| --- | --- | --- |
| `KUBECONFIG` | The management cluster's admin kubeconfig. | Required |
| `KUBEHENGE_E2E_API_ENDPOINT` | The management cluster's API, such as `https://192.0.2.10:6443`. | Required |
| `KUBEHENGE_E2E_NAMESPACE` | One of the module's `extra_cluster_namespaces`, added to the check. | Unset |

### `pkg/provisioner/e2e_test.go`

The test of a cluster's own Proxmox VE objects, signed in as Kubehenge's controller, run by `make e2e-volumes`. The names are as the management cluster names them.

```sh
go test -tags e2e -count=1 -v -run TestVolumesEndToEnd ./pkg/provisioner/
```

| Variable | Meaning | Default |
| --- | --- | --- |
| `KUBEHENGE_PROXMOX_URL` | The Proxmox VE API's address. | Required |
| `KUBEHENGE_PROXMOX_CA` | The API's CA file, when the system does not trust it. | The system's trust |
| `KUBEHENGE_PROXMOX_TOKEN` | An administrator's token, only to check what is left. | Required |
| `KUBEHENGE_E2E_CONTROLLER_TOKEN` | The controller's token, as `management-cluster/` creates it. | Required |
| `KUBEHENGE_E2E_WORKLOAD_POOL` | The pool of the workload clusters. | `kubehenge` |
| `KUBEHENGE_E2E_CLUSTER_GROUP` | The group of the clusters' users. | `kubehenge-clusters` |
| `KUBEHENGE_E2E_CLUSTER_ROLE` | The role of the clusters' users. | `kubehenge-cluster-vms` |
| `KUBEHENGE_E2E_LOCAL_STORAGE` | One of the workload storages that is local to each node. | `local` |

### `test/e2e/host-networks.sh`

The installer's choice of network on three layouts of the node's own network. It moves the node's default route, so it runs only in the Proxmox VE container of `test/e2e/ci/up.sh`, through `test/e2e/ci/run.sh`.

```sh
test/e2e/host-networks.sh <release archive>
```

### `test/e2e/ci/`

The scripts CI runs the lanes with. `up.sh` starts Proxmox VE in a container, `run.sh` runs a test there, `egress.sh` puts the guests behind TLS inspection or a proxy, and `guests.sh` and `guard.sh` watch the machine's memory and load.

| Variable | Meaning | Default |
| --- | --- | --- |
| `KUBEHENGE_E2E_PVE_BUILT` | `1` runs the loaded `kubehenge-e2e-pve` image instead of building it. | Unset |
| `KUBEHENGE_E2E_PVE_VERSION` | The `pve-manager` version a build installs. | The repository's newest |
| `KUBEHENGE_E2E_IPV6` | `1` gives the Docker network and the route to the VMs' bridge IPv6. | Unset |
| `KUBEHENGE_E2E_PVE_MEMORY_MIB` | The memory Proxmox VE has and reports. | The machine's |
| `KUBEHENGE_E2E_TALOS_FROM` | The Talos release a Talos cluster starts on before its upgrade. | The release before the template one |
| `KUBEHENGE_E2E_LANE` | The lane's tests, for what is made ready for all of them at once. | The test |
| `KUBEHENGE_E2E_MANAGEMENT_MEMORY` | A management node's memory in MiB. | Depends on the lane |
| `KUBEHENGE_E2E_MANAGEMENT_MEMORY_MIN` | The least memory of a management node in MiB. | 3584 |
| `KUBEHENGE_E2E_RELEASES` | `github` leaves the lane without the runner's release mirror. | Unset |
| `KUBEHENGE_E2E_KEEP_TEMPLATES` | The template slots backed up for the Actions cache, as in `1 2`. | Unset |
| `KUBEHENGE_E2E_WORKLOAD_KUBECONFIG` | A workload cluster's kubeconfig for the log scan. | Unset |
| `KUBEHENGE_E2E_PROXY_URL` | The proxy the management cluster goes through, as `egress.sh` exports it. | Unset |
| `KUBEHENGE_E2E_NO_PROXY` | The proxy's exceptions, comma-separated. | Required with `PROXY_URL` |
| `KUBEHENGE_E2E_PROXY_USER` | The proxy's user. | Unset |
| `KUBEHENGE_E2E_PROXY_PASSWORD_FILE` | The file of the proxy's password. | Required with `PROXY_USER` |
| `KUBEHENGE_E2E_PROXY_CA` | The file of the proxy's CA. | Unset |
| `KUBEHENGE_E2E_SITE_CA` | The Site CA file. | Unset |
| `KUBEHENGE_E2E_EGRESS_ENV` | A file of the proxy settings the template builds read. | Unset |
| `KUBEHENGE_E2E_TIME_SERVER` | The time server the nodes use where only the proxy leads out. | Unset |
| `KUBEHENGE_E2E_BALLOON_FILE` | One `<name pattern> <MiB>` per line, the least memory a matching guest's balloon may take it down to. | `balloon.txt` in `RUNNER_TEMP` |
| `KUBEHENGE_E2E_TRIM_BELOW` | MiB of available memory below which the guests drop their page cache. `0` turns it off. | 2048 |
| `KUBEHENGE_E2E_TALOSCTL_TIMEOUT` | Seconds a `talosctl` call may take. | 60 |
| `KUBEHENGE_E2E_GUESTS_PROC` | The `/proc` `guests.sh` reads. | `/proc` |
| `KUBEHENGE_E2E_GUARD_INTERVAL` | Seconds between two of the guard's looks. | 5 |
| `KUBEHENGE_E2E_GUARD_REPORT` | Seconds between two of the guard's reports. | 60 |
| `KUBEHENGE_E2E_GUARD_TALOSCONFIG` | The management cluster's talosconfig, for the guard to record it too. | Unset |
| `KUBEHENGE_E2E_GUARD_PROC` | The `/proc` `guard.sh` reads. | `/proc` |

## Demo mode

`kubehenge serve --demo` serves the real interface over sample clusters held in memory, at `http://127.0.0.1:8443`. It signs in an administrator, refuses every change but an assistant's, which stays in memory, and reaches no Proxmox VE host or cluster. Without `--tls-cert` it serves plain HTTP, on a loopback address only.

```sh
make web && go run ./cmd/kubehenge serve --demo
make screenshots   # docs/images, from the demo in a headless Chromium
```

The sample fleet is in `pkg/ui/demo-fleet.json`. Its ClusterClasses are the chart's, kept in `pkg/ui/demo-classes.json`. After a change to the chart's ClusterClasses, `go test ./pkg/ui -run TestDemoClassesMatchTheChart -update-demo-classes` rewrites the file.

`make screenshots` fixes the window, the colour scheme and both clocks. A second run gives the same images. Run it after a change to a page the docs show.

`make ui-flows` runs the flow tests in `web/flows` against the demo, in CI's fast tier. Each spec follows one flow a user takes. A flow that changes something runs to its last click. The spec then checks the request the page sent and how the page shows the demo's refusal. It also fails on a console error or a failed request it did not expect.

`FLOWS=flows/sign-in.flow.ts make ui-flows` runs one spec. CI runs the tests in three shards, each on its own runner (`SHARD=1/3 make ui-flows` runs the first). A failed CI run uploads Playwright's report as `ui-flows-report`.

## End to end without a Proxmox VE host

CI runs the end-to-end tier with Proxmox VE in a container (`.github/workflows/e2e.yml`), one lane per machine. A lane is one test, or two short ones run one after the other ([below](#lanes-of-two)). A draft pull request runs no tier. Marking it ready for review starts them all, and each later push reruns them. A lane passes when its last try passed, even after an earlier try lost its runner. The `e2e` check stays pending while the pull request is a draft, so auto-merge waits for it.

### What a pull request runs

- A ready pull request runs the tests its changes need (`test/e2e/ci/scope.sh`) on its merge ref. The branch must be up to date with main, so that tree is the one that lands.
- The script picks none for documentation alone and five lanes for a change it cannot place: the appliance and one lifecycle lane of each distribution (`kubeadm`, `rke2-machines`, `k3s-machines`, `talos`). The nightly run and a dispatch that asks for every lane still run all of them.
- A path with a rule picks only the tests that run its code. Several paths pick the union.
- A release pull request changes `Chart.yaml`, which picks no test. The release waits for a green nightly run instead ([releasing.md](releasing.md#how-it-is-built-and-signed)).
- The web interface and the appliance's commands pick the appliance test. The interface's Go code adds the k3s machines part.
- One distribution's ClusterClass picks its own tests and those that install the chart.
- Every test a rule names must be in the list of `nightly.sh`.
- The nightly run's five extra tests join a pull request only for their own scripts and the code only they exercise (`scope.sh` names it). Rancher's also joins for a change to the chart's `addons.rancher` values.
- The lane behind TLS inspection (`appliance+tls-inspection`) joins for the code that reads the proxy and the Site CA and for `egress.sh`, beside the lanes the path brings. It adds one lane to the run and waits for a runner. The nightly run runs `k3s-addons-a+tls-inspection` as a lane of its own, as it does `appliance+proxy`, `k3s-addons-a+proxy`, `appliance+proxy-inspecting` and `k3s-addons-a+proxy-inspecting`, so that no lane behind them outlasts the others.

### The nightly run

- The nightly run (`test/e2e/ci/nightly.sh`) runs every test and adds these:
  - the management cluster's upgrade
  - Rancher
  - a control plane of three servers
  - a two-node Proxmox VE cluster
  - the upgrade from the latest published appliance
  - the management cluster growing from one node to three
  - `appliance+recreate-bucket`, which deletes every management VM and recreates the cluster from the bucket's snapshot
  - `appliance+recreate-volume`, which does the same from the backup volume
  - `appliance+dead-host`, which joins a second node, moves a management node to it while running, then cuts the node off, removes it from the Proxmox VE cluster and checks that the management node on it is made again on the first node, with the other two untouched
  - `host-networks`, which installs the appliance without `--bridge`, `--vlan`, `--mtu` or `--gateway` on three layouts of the node's network, one after the other: a VLAN-aware bridge with the node's address on `vmbr1.20`, a bridge with MTU 9000 and an Open vSwitch bridge with the node's address on a tagged internal port. It checks the bridge, tag and MTU the installer chose and that the interface answers. It makes no cluster.
  - the seven lanes [behind TLS inspection and proxies](#behind-tls-inspection-and-proxies)
  - `offline-templates`, which builds every RKE2, k3s and kubeadm template on each node OS, FIPS mode included, and fails if any VM had a network device while it baked or a template lacks its line, node OS, build or hardware in the listing. Name it in a dispatch's `tests` to run it alone. The other lanes' templates, Talos's too, are built the same way (no network device).
- It runs kubeadm's test on IPv4 and IPv6 too, as `kubeadm+calico+dual-stack`.
- It runs every part of each workload distribution's test once more on another CNI of its class and another node OS. The run drops CIS hardening every other night and rotates the combination.
- In that rotation, RKE2's and k3s's nodes download their releases from GitHub (`+github-releases`). Every other lane serves them from the runner as a release mirror (`test/e2e/ci/releases.sh`).
- `k3s-addons-b` gives its clusters that mirror as their own. The other lanes give it to the management cluster.
- A dispatch of the workflow names the tests to run, or runs that night's set. With `fresh` it bakes every template from the mirrors, as the nightly run does.

### Behind TLS inspection and proxies

Four options put the guests behind mitmproxy (`test/e2e/ci/egress.sh`). The appliance and the workload tests take one each, after a `+`. The runner's rules touch only the guests' bridge, and they go when the test ends. mitmproxy streams bodies over 1 MiB, so that image layers do not fill the runner's memory.

- `+tls-inspection`: nft redirects the guests' port 443 to mitmproxy in transparent mode, which re-signs each connection with an intermediate and sends it in the chain. The Site CA is the root alone, whose name the intermediate gives in another string encoding (`test/e2e/tlsca`). Plain HTTP and DNS go as before.
- `+tls-inspection-recovery`: the appliance's own store holds a copy of the proxy's root that Go links its intermediate to. A Site CA of another root must be refused before any Apply, naming the root. The first setup then lacks the Site CA and must fail with the interface naming a certificate a node rejected. The same setup with the CA then finishes with no node touched.
- `+proxy`: nft drops the guests' direct egress, and the only way out is a CONNECT proxy that asks for a user name and password and only tunnels. Each run makes a new password with characters a proxy address has to escape. Kubehenge's proxy setting names the proxy. Its time server setting names the runner's NTP server on the bridge (`test/e2e/ntp`), since the default one is out of reach. The workload test sets no `egressProxy`, so its nodes and add-ons take the management side's proxy and credentials by default.
- `+proxy-inspecting`: the same with a proxy that re-signs TLS and asks for none. Its CA is the proxy's CA bundle. The workload test sets no `egressProxy` or `trustedCAs`, so its nodes take the management side's proxy and CA by default.

A test passes only if mitmproxy's log shows each guest of the path going through it: the appliance and the management nodes, the workload nodes and the template build. The proxy lanes also fail when the proxy was asked for an address inside the lab, which the guests' no-proxy list leaves out, or when the proxy's password appears in a log. A `+proxy` lane also fails when the proxy refuses any request for its credentials. The log of a failed lane is in its artifacts as `egress-flows.log`. Every failed lane also keeps the Cluster API operator's provider objects and the log of the Job that waits for them.

Proxmox VE's own downloads do not pass through the proxy, and the Site CA does not cover them.

### Images and templates

- The nightly run builds Proxmox VE's image afresh and keeps it, with Go's build cache, for the day's runs.
- One job builds the `kubehenge` binary and the controller's, capmox's and the Add-on Provider for Helm's images once per run (`test/e2e/ci/build.sh`). Each lane's registry serves them under the same digests. Both leave out the pin of the k3s release the lanes upgrade to, so `k3s-machines` proves an upgrade to a release Kubehenge does not ship and that its checksums are kept.
- The images of capmox and the Add-on Provider are checked against `management-cluster/versions.tf` as in a release.
- A lane restores its kubeadm, RKE2 and k3s templates from the Actions cache, kept under a hash of each bake's inputs (`test/e2e/ci/templates.sh`).
- The nightly run bakes every template afresh from the mirrors and keeps those whose inputs changed. Talos's templates are only downloaded.
- Each push to main builds the image and bakes the templates whose keys the cache lacks (`e2e-image.yml`). The next pull request run after a change to their inputs finds them.

### Retries and lost runners

On a machine whose KVM lacks pause-loop exiting, guests that outnumber its CPUs can starve each other whatever their sizes. A test runs there with restarts reported, not failed (`KUBEHENGE_E2E_RESTARTS=report`). This covers the workload test's restart checks and every restart the log scan finds, repeated ones included. OOM kills, crashes, pods not ready and a rebooted node still fail.

A try whose runner GitHub stops or loses never runs its last step. The next try then runs the test again on a fresh machine. A test that fails ends its lane at once, unless the guard's record shows the runner ran short of memory, either a minute under the memory floor or pressure past its limit. The next try then runs the test again, up to the fourth, which runs wherever it lands. The failed try stays a failed job with its own log, and GitHub shows the whole run as failed. The `e2e` job judges each lane by its last try, for a pull request and for a release.

### The Actions cache

The repository's cache holds 10 GB. Past that, GitHub evicts the entries read least recently. Only runs on main save, and main keeps each family's newest entry alone (`scripts/cache-prune.sh`, run by `cache.yml` and `e2e-image.yml`). A closed pull request's entries are deleted, as are those a dispatch saved on its branch.

| Family | Saved by | Size |
| --- | --- | --- |
| `ci-` | `ci.yml` on a push to main | 3.6 GB |
| `e2e-go-` | `e2e-image.yml` once `go.sum` or `web/package-lock.json` changes, the nightly run | 2.2 GB |
| `e2e-pve-` | `e2e-image.yml`, the nightly run | 0.4 GB |
| `e2e-template-` | `e2e-image.yml`, the nightly run, a dispatch | 2.8 GB: 0.4 GB for each of RKE2's and k3s's, 0.8 GB for each of kubeadm's two |
| `tools-` | The workflows that install tools, on main once `scripts/tools.sh` changes: one entry for each list of tools. Releases, `website.yml`, `fuzz.yml` and `e2e-image.yml` download them instead | under 1 GB |
| `website-`, `fuzz-` | `website.yml`, `fuzz.yml` | under 0.1 GB |

Together that is about 9 of the 10 GB. A template whose inputs change replaces its entry. One no test needs any more is deleted.

If the cache still outgrows 10 GB, GitHub evicts the entry read longest ago. That is a fuzz target's or the website's first, read once a week. A template evicted next is baked again by the following push to main, while lanes bake it themselves meanwhile.

### Running them yourself

Any Linux machine with Docker, `/dev/kvm` and about 16 GB of free memory can do the same:

```sh
scripts/tools.sh ~/.local/kubehenge-tools && export PATH=~/.local/kubehenge-tools:$PATH
test/e2e/ci/up.sh /tmp/e2e          # Proxmox VE in a container, a registry beside it
test/e2e/ci/run.sh /tmp/e2e rke2    # or management-cluster, management-cluster-upgrade, appliance, appliance-upgrade, management-grow, kubeadm, k3s, talos, rke2-etcd, rke2-machines, k3s-etcd, k3s-machines, kubeadm-addons-a, kubeadm-addons-b, kubeadm-addons-c, rke2-addons-a, rke2-addons-b, rke2-addons-c, rke2-addons-d, k3s-addons-a, k3s-addons-b, talos-addons-a, talos-addons-b, talos-addons-c, rancher, cluster-mesh, node-image-refresh, autoscaler, services, control-plane-ha, change-mix, two-nodes
test/e2e/ci/run.sh /tmp/e2e kubeadm+calico+rocky-10+cis-off   # a workload test or an add-on part with its CNI, node OS or no CIS hardening
test/e2e/ci/run.sh /tmp/e2e management-cluster-upgrade+management-3584   # any test but the appliance's three, its management node at 3584 MiB
test/e2e/ci/run.sh /tmp/e2e kubeadm+calico+dual-stack   # IPv4 and IPv6, IPv4 first, or +ipv6-first (up.sh then needs KUBEHENGE_E2E_IPV6=1)
test/e2e/ci/run.sh /tmp/e2e k3s+github-releases   # RKE2 or k3s nodes download from GitHub, without the runner's release mirror
test/e2e/ci/run.sh /tmp/e2e appliance+recreate-bucket   # the appliance test, its management cluster lost and recreated from the bucket, or +recreate-volume from the backup volume
test/e2e/ci/run.sh /tmp/e2e appliance+dead-host   # the appliance test with a second node: a management node moves to it, then the node is lost and the management node replaced
test/e2e/ci/run.sh /tmp/e2e k3s-addons-a+proxy   # behind TLS inspection (+tls-inspection) or a proxy (+proxy, +proxy-inspecting), needs sudo, nft and mitmdump
```

The nightly rotation leaves both options out. `ipv6-first` runs on dispatch only.

The control plane of three servers stays on k3s. Three k3s servers at the class's least of 4096 MiB fit beside a worker and the management cluster. RKE2's and kubeadm's need bigger workers too. A minor upgrade of three servers needs a fourth beside them while each is replaced, which the machine's memory does not hold.

The two Proxmox VE nodes share the machine, so they test placement, clones and a node leaving, not a node's hardware failing. Proxmox VE HA restarting VMs on another node is not run. It fences a failed node through a watchdog, which a container lacks. The lane checks the HA resources and rules Kubehenge writes, with the HA manager not running.

### What the machine records

Each try records what the machine and its VMs take every 15 seconds (`test/e2e/ci/guests.sh record`). That is the machine's memory, swap, disk and CPUs. Per VM it is the QEMU process's CPU time, resident memory, swap and disk reads. It also records how long the VM's threads waited on CPU, memory and disk (its cgroup's pressure).

The log's "The guests' load" step sums it up per minute. It gives each VM's busiest minute, most memory, fastest reads and longest waits. A VM stalled on the machine's CPUs shows as CPU waits. One stalled on its disk shows as disk waits and reads.

"The management cluster's etcd" step reads each management node's etcd log, pass or fail (`guests.sh etcd`). It counts the slow disk syncs (over 1 s), the slow requests (over 100 ms) and the requests that timed out, each with the longest. The figures go into the job summary and the `e2e-etcd-<lane>` artifact. A lane that removed the management cluster has no figures.

#### CPU and page cache

The guests' vCPUs outnumber the runner's CPUs and compete for them. The management node runs at a higher CPU weight (`node_cpu_units`), which keeps its API server answering while the workload guests are busy.

Under pressure the machine keeps its page cache rather than the guests' memory (`vm.swappiness=10`) and starts reclaiming earlier (`vm.watermark_scale_factor=200`). Cloning a template then evicts cached disk blocks instead of a running control plane.

While the machine has under 2 GiB available, the recorder asks each guest through its agent to drop its page cache (`KUBEHENGE_E2E_TRIM_BELOW`, 0 turns it off). It asks each guest at most every 2 minutes, and free page reporting hands the freed memory back. Talos guests run no commands, so they keep theirs. "The guests' load" lists each guest that dropped its cache.

#### Balloon minimums

The management node's balloon gives back at most 512 MiB, down to a minimum of 3584 MiB (`KUBEHENGE_E2E_MANAGEMENT_MEMORY_MIN`). Proxmox VE inflates the balloon towards it once the machine passes 80 % memory use.

The nodes of `rke2-etcd`, `rke2-machines`, `appliance-upgrade` (whose cluster is `e2e-upgrade`), `kubeadm`, `talos`, `k3s-machines` and `change-mix` have balloons too. Their sizes stay as the class sizes them (4096 MiB for RKE2, the least it documents). The table is for RKE2, and the other classes' minimums follow the same rule from their own figures. Their minimums are the memory Kubehenge's figures say a node needs, plus the 192 MiB the guest's kernel keeps:

| Node | Size (MiB) | Balloon minimum (MiB) |
| --- | --- | --- |
| Management node | 4096 | 3584 |
| Control plane | 4096 | 3312 |
| Worker | 4096 | 1536 |

`balloon_tests` in `test/e2e/ci/room.sh` names the tests. The workload test works the minimums out and the recorder sets them on each VM (`guests.sh`).

#### Measured room

With a control plane replaced, the four VMs held 16604 MiB with QEMU's overhead, and the least memory available was 100 to 300 MiB. A control plane used 2440 MiB of its 3908 MiB and a worker 576 MiB. At the minimums the VMs hold 11964 MiB.

`test/unit/runner-room.sh` checks that each such test's VMs at their minimums leave 512 MiB. That is the runner's memory less the VMs and less what its own processes and kernel keep. `room.sh` holds all three figures.

The add-on tests use up to 2752 MB on the node. At a minimum of 3072 MiB the node saw only 2874 MB. Its page cache thrashed, and every controller lost its lease.

### How much the guests may take

The runner has 15983 MiB of memory. Besides the guests' QEMU processes, about 3.3 GiB of it is not available:

- The runner's own processes, the Proxmox VE container and the kernel hold about 1.9 GiB.
- The kernel keeps about 1.1 GiB free or as cache it does not count as available, at `vm.watermark_scale_factor=200`.

Each QEMU process holds about 55 MiB more than its guest's memory. The guests have room in 12 GiB:

- With 12 GiB of guests the runner kept 476 to 520 MiB available and read nothing back from swap. Memory pressure stayed at 8 % of 10 seconds at most.
- With 13.4 GiB the page cache fell to 1 GiB and the runner reread up to 190 MB/s. A control plane's etcd stalled for 6 s.

Swap is no room for guests, since one read back from swap stalls until its own checks fail.

#### Each test's guests

Every node is at the least Kubehenge allows for what its test switches on. With GitOps the worker also holds the memory its Git server and test pods request, 208 MiB (`gitea_request_mib`, `gitops_agnhost_pods` and `agnhost_request_mib` in `common.sh`). A worker is sized for the larger of what its pods use and what they request. The management node has the module's default 4 GiB.

A CNI other than the class's default grows the control plane ([clusters.md](clusters.md#machines)). Its pods that run once per cluster can grow the worker too, as Calico's grow `talos-addons-c`'s to 3072 MiB, with the 520 MiB that its pods use on a Talos worker (`kubehenge.dev/cni-memory`). The worker column is the default CNI's. The guests of each add-on part together, per CNI, in MiB:

| Test | Worker | Default CNI | Cilium | Calico |
| --- | --- | --- | --- | --- |
| `kubeadm-addons-a` | 3648 | 11840 | (default) | 12688 |
| `kubeadm-addons-b` | 2368 | 10576 | (default) | 12000 |
| `kubeadm-addons-c` | 2552 | 10744 | (default) | 12168 |
| `rke2-addons-a` | 4096 | 12288 | 12288 | 12288 |
| `rke2-addons-b` | 4096 | 12288 | 12368 | 12288 |
| `rke2-addons-c` | 4096 | 12288 | 12288 | 12288 |
| `rke2-addons-d` | 4096 | 12288 | 12288 | 12288 |
| `k3s-addons-a` | 3392 | 11584 | 11584 | 11760 |
| `k3s-addons-b` | 3320 | 11512 | 11832 | 12480 |
| `talos-addons-a` | 3648 | 11840 | 11840 | 12360 |
| `talos-addons-b` | 2368 | 10560 | 10560 | 11080 |
| `talos-addons-c` | 2552 | 10744 | 10744 | 11264 |

#### Tests above 12 GiB

`kubeadm-addons-a`, `k3s-addons-b` and `talos-addons-a` with Calico and `rke2-addons-b` with Cilium outgrow 12 GiB with that management node. They run one of 3584 MiB (`run.sh`), which brings them to 12176, 11968, 11848 and 11856 MiB. `two-nodes` runs one of 3584 MiB too, as both its nodes' guests run at once while its machines move between them. `appliance+dead-host` runs its three management nodes at 3584 MiB through an OpenTofu `*_override.tf` in the appliance's working directory, since the appliance's root module passes no memory. The guard's samples show what the management node uses in every run (below).

These tests outgrow 12 GiB as well. Only the RKE2 ones read back from swap past the guard's line, 570 to 1220 MiB in a minute:

| Test | Steady | Peak | At the peak |
| --- | --- | --- | --- |
| `rke2-etcd` | 12288 | 16384 | a control plane replaced |
| `rke2-machines` | 12288 | 16384 | two workers, or a control plane replaced |
| `kubeadm` | 10240 | 14336 | a control plane replaced |
| `k3s-etcd`, `k3s-machines` | 9280 | 13376 | a control plane replaced |
| `talos` | 9536 | 13632 | a control plane replaced |
| `cluster-mesh`, `rancher` | 14336 | 14336 | two one-node clusters |
| `node-image-refresh` | 9216 | 14336 | the node replaced |
| `autoscaler` | 9216 | 13312 | two workers |
| `services` | 7168 | 9216 | one node |
| `control-plane-ha` | 9216 | 17408 | three servers |
| `management-grow` | 10752 | 10752 | three management nodes |

The guard names every run whose guests outgrew the memory (below).

#### Lanes of two

A pull request runs 23 lanes, 16 at once, the longest first. That leaves four of a run's 20 jobs free for the tries that hand a lane to a fresh runner. Four pairs of tests share a lane, the second test after the first (`scope.sh`):

| Lane | Guests at the peak (MiB) | Time (min) |
| --- | --- | --- |
| `appliance,management-cluster` | 5120, then about 8900 | about 48 |
| `k3s-etcd,cluster-mesh` | 13376, then 14336 | about 48 |
| `k3s-addons-b,autoscaler` | 11200, then 13312 | about 50 |
| `talos-addons-b,services` | 10560, then 9216 | not measured yet |

- `run.sh` starts the second test only once no workload cluster and no VM of the first is left. A lane's peak is therefore its larger test's, as when each ran alone.
- The second test keeps the management cluster, its backup targets and the templates the first made. Each test serves the S3 store itself, and the first's store has stopped before the second's starts on the same ports.
- A failed lane names its failed test in the log, as an error and in the run's summary.
- A dispatch can name a pair as one test, as in `k3s-etcd,cluster-mesh`. The nightly run gives a pair's first test the night's options and runs the second as in a pull request.

### The guard

A guard (`test/e2e/ci/guard.sh`) keeps the CI agent's own processes out of the OOM killer's choice and their memory out of reclaim. It samples the machine's memory, page cache, swap, free disk and pressure every 5 seconds. Pressure on memory, disk and CPU comes over the last 10 seconds and the last minute. It ends the test while the machine can still report, once any of these holds:

- memory and swap together fall under 1.5 GiB
- every task has waited on memory for half of the last minute
- the OOM killer has ended a process
- a file system has under 2 GiB free

#### What it reports

The guard reports what held the memory (the VMs by name, the largest other processes, the last samples and the kernel's lines on memory). The test then fails like any other and keeps its artifacts.

The log's "The runner's room" step gives how near each run came to these floors. It also gives the least memory available and page cache, and how much was read back from swap.

#### The management node's figures

Once the management cluster is up, each sample also holds the management node's own memory, read through Talos's API: `mgmt_used`, `mgmt_available` and its memory pressure. "The runner's room" gives the node's most memory used and least available. The node's figures end no test.

#### Memory pressure

The guard judges memory by what slows a test: every task waiting on memory, and reads back from swap. Little memory available is no sign, since the kernel keeps a reserve it does not count.

- The line for pressure is 10 % of 10 seconds. Lanes that read nothing back from swap peaked at 9 %, those that leaned on swap at 17 to 30 %.
- The line for swap is 256 MiB read back in a minute. Lanes that leaned on swap read 570 to 1220 MiB.

Past either line the guests have strained the runner. That ends no test, since such guests slow rather than fail. The guard names it when the test ends. It is an error beside a failure such as a lost lease and a warning when the test passed. A minute or more under 1 GiB available is printed as a figure.

#### When a runner is lost

A runner that is lost uploads no artifacts, and GitHub may keep none of its log either. So the test's log gets the guard's latest sample once a minute, as a `runner:` line. A check run named `runner (<lane>)` gets the same sample each minute, with the guard's peaks and each VM's load (`test/e2e/ci/beacon.sh`). A lost runner leaves that check run in progress.

### What a failed test leaves

When a test fails, the try's artifact holds the clusters' objects and pods' logs, with the earlier run of every container that restarted. It also holds what each running VM held through its guest agent (`guests.sh collect`):

- its state and pressure
- the distribution's services' journal and every line about etcd in it
- the logs of the static pods and of restarted containers as the kubelet keeps them
- the kernel's log
- etcd's members, status, health and metrics as the node sees them

#### Talos VMs

A Talos VM's guest agent runs no commands, so a Talos VM is read through Talos's API with talosctl and its cluster's talosconfig:

- its stage, its services' states and events, its memory, pressure and processes and the kubelet's containers
- the logs of machined, apid, trustd, both containerd instances, the kubelet and etcd
- the API server's and restarted containers' logs as the kubelet keeps them
- the kernel's log
- on a control plane, etcd's members, status and alarms

A node whose API does not answer is asked once, and every call is cut off after a minute. These still read when a cluster's Kubernetes API no longer answers. Tokens and passwords are redacted from them, and the talosconfigs stay out of them.

The management cluster's talosconfig comes from the module's state. In the appliance lanes the appliance made the cluster, so its test keeps the credentials in the Proxmox VE container once the setup ends.

### The Proxmox VE container

`up.sh` builds `test/e2e/pve`, a one-node Proxmox VE on Debian 13 that runs on the machine's own kernel and starts VMs on its KVM. The build installs the newest pve-manager of Proxmox VE's repository (`scripts/pve-version.sh`) and fails unless `pveversion` reports it. The cached image's key holds that version, so a release made since it was built gets a new image, and `up.sh` prints the version each lane runs on. Like every node it runs an SSH server and reaches itself over SSH as root, which `up.sh` checks. Proxmox VE copies a volume, such as a CSI volume snapshot, through SSH even within one node.

`up.sh` gives the VMs the bridge 172.20.99.0/24 with a name server that asks this machine's own, so they need no public one. It gives the containers 172.21.99.0/24, routes this machine to the bridge (with `sudo`) and writes the settings `run.sh` reads.

#### What run.sh builds

`run.sh` builds the controller from the working tree and pushes it to the registry, unless `build.sh` built it into `<work directory>/build`. It applies the management cluster (`test/e2e/ci/main.tf`) with the container's CA trusted only by its own processes (`SSL_CERT_FILE`), not the machine's trust store. Meanwhile it creates the templates the test needs from the working tree's recipes. Each kubeadm, RKE2 or k3s build must hand out its boot log through its guest agent. Then it runs the test.

`management-cluster` runs the volumes test while the management cluster is up, before destroying it. `templates-talos`, `templates-os-a` and `templates-os-b` run the templates test's parts on Proxmox VE alone. For `appliance`, `run.sh` builds three releases instead and runs the test in the container, whose appliance sets the management cluster up itself.

#### Two nodes and removal

For `two-nodes` and `appliance+dead-host`, `run.sh` first joins a second node, `pve2`, from the same image to the first in a Proxmox VE cluster (`test/e2e/ci/second-node.sh`). The two VM bridges are joined at layer 2 through a Docker network of their own, the first keeping the gateway and name server. A directory both mount is their shared storage `shared`, which the management cluster and the templates then use.

`pve2` has 6656 MiB of memory of its own, as a second host would. lxcfs on the runner serves it a `/proc/meminfo` with its container's limit as the total. The first node reports the runner's memory, `pve2`'s use included. In `appliance+dead-host`, whose three management nodes start on the first node, it has 15872 MiB of its own (`KUBEHENGE_E2E_PVE_MEMORY_MIB` for `up.sh`).

The step that blocks the first node's API drops port 8006 on it from every address but the second node's, so the relay and the provider fall back to the second node.

A budget of its own for the first node does not fit beside `pve2`'s. The test's last step would need 4096 MiB free on it and 4505 on `pve2`, beside 8 GiB of guests. So the test checks only that `pve2` rejoins the placement.

Remove everything with `docker rm -f kubehenge-e2e-pve kubehenge-e2e-pve2 kubehenge-e2e-registry kubehenge-e2e-lxcfs && docker network rm kubehenge-e2e kubehenge-e2e-vms` (the second node, lxcfs and network only where `two-nodes` ran), `sudo umount <work directory>/lxcfs` where lxcfs ran, and `sudo ip route del 172.20.99.0/24`.

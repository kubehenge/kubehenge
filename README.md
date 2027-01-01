<!-- markdownlint-disable-next-line MD033 -- Markdown can neither size an image nor mark it decorative. -->
# <img src="web/src/logo.svg" alt="" width="40" align="top"> Kubehenge

Kubernetes for Proxmox VE.

[![Latest release](https://img.shields.io/github/v/release/kubehenge/kubehenge?label=alpha)](docs/changelog.md)
[![CI](https://github.com/kubehenge/kubehenge/actions/workflows/ci.yml/badge.svg?branch=main&event=push)](https://github.com/kubehenge/kubehenge/actions/workflows/ci.yml?query=branch%3Amain)
[![End-to-end](https://github.com/kubehenge/kubehenge/actions/workflows/e2e.yml/badge.svg?event=schedule)](https://github.com/kubehenge/kubehenge/actions/workflows/e2e.yml?query=event%3Aschedule)
[![CodeQL](https://github.com/kubehenge/kubehenge/actions/workflows/codeql.yml/badge.svg?branch=main)](https://github.com/kubehenge/kubehenge/actions/workflows/codeql.yml?query=branch%3Amain)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/kubehenge/kubehenge/badge)](https://scorecard.dev/viewer/?uri=github.com/kubehenge/kubehenge)
[![SLSA Build L3](https://img.shields.io/badge/SLSA-Build%20L3-2f6f4e)](docs/releasing.md#how-it-is-built-and-signed)
[![SBOM SPDX](https://img.shields.io/badge/SBOM-SPDX-2f6f4e)](docs/releasing.md#what-is-attested)
[![Sigstore signed](https://img.shields.io/badge/Sigstore-signed-2f6f4e)](docs/releasing.md#what-is-attested)
[![Made for Proxmox VE 9](https://img.shields.io/badge/Made%20for-Proxmox%20VE%209-e57000)](docs/install.md)
[![Go](https://img.shields.io/github/go-mod/go-version/kubehenge/kubehenge)](go.mod)
[![Licence](https://img.shields.io/github/license/kubehenge/kubehenge?label=licence)](LICENSE)
[![Docs](https://img.shields.io/badge/docs-kubehenge.dev-2f6f4e)](https://kubehenge.dev)

**[kubehenge.dev](https://kubehenge.dev)** · [Install](docs/install.md) · [Clusters](docs/clusters.md) · [Changelog](docs/changelog.md) · [Roadmap](docs/roadmap.md)

> [!WARNING]
> **Alpha. Do not use it in production.** Any release may change Kubehenge completely, its settings, interface and ClusterClasses included. Nothing is guaranteed yet to keep working from one release to the next.

![The cluster list: seven clusters across kubeadm, RKE2, k3s and Talos, one degraded by a crash-looping pod and one upgrading](docs/images/fleet.png)

Kubehenge creates and runs Kubernetes clusters on Proxmox VE. You manage them from a web interface that signs in with your Proxmox VE users, LDAP, Active Directory and OpenID Connect realms included.

VMware's vSphere Kubernetes Service is built on Cluster API. Kubehenge does the same job on Proxmox VE, also on Cluster API.

## What it does

Kubehenge is written with AI coding agents. Every change passes lint, unit tests and the end-to-end lanes its code needs before it merges.

- **Create, scale, upgrade and delete clusters** on Proxmox VE, from the interface or with `kubectl apply`. Upgrades replace nodes one at a time. A node not ready for five minutes is replaced too.
- **A distribution per cluster:** kubeadm (upstream Kubernetes), RKE2, k3s or Talos Linux, with the distribution's own CNI, Cilium or Calico.
- **Proxmox VE built in:** the Proxmox CSI plugin for volumes, its cloud controller manager and a control-plane virtual IP.
- **Clusters kept apart.** Each cluster gets its own Proxmox VE pool, user and API token, with rights on its own VMs and volumes only.
- **Upgrades without a shell.** Clusters upgrade Kubernetes inside a window you set. Kubehenge upgrades itself to signed releases only, from a button or automatically.
- **Told when something breaks.** A failed run, a management cluster problem or a cluster's health item reaches a webhook, ntfy or email. Activity lists who did what for 90 days.

## What runs where

Kubehenge puts three things on your Proxmox VE nodes: one small container and two kinds of VM.

```mermaid
flowchart TB
    you(["You: browser, CLI or kubectl"])

    subgraph pve["Your Proxmox VE nodes"]
        direction TB
        subgraph appliance["Appliance: one LXC container"]
            ui["Web interface<br>sign-in with Proxmox VE users"]
            headlamp["Headlamp<br>for every cluster"]
            updater["Updater<br>signed Kubehenge releases"]
        end
        subgraph management["Management cluster: 1, 3 or 5 Talos VMs"]
            capi["Cluster API and its providers<br>build and replace the VMs"]
            controller["Kubehenge controller<br>add-ons, upgrades, autoscalers"]
        end
        subgraph clusters["Your clusters: VMs cloned from templates"]
            nodes["Control-plane and worker VMs<br>kubeadm, RKE2, k3s or Talos"]
            builtin["Always in each cluster<br>CNI, Proxmox CSI, cloud controller, Traefik"]
            addons["Add-ons you choose<br>monitoring, logs, backups, GitOps, Rancher, more"]
        end
        pveapi[("Proxmox VE API")]
    end

    you -->|HTTPS| ui
    you -.->|kubeconfig| nodes
    ui -->|sets up, upgrades, backs up| management
    ui -->|cluster objects| capi
    capi -->|clone, size, start, delete VMs| pveapi
    controller -->|install and upgrade| addons
    builtin -->|volumes, node addresses| pveapi
```

| Part | Runs on | What it does | Size |
| --- | --- | --- | --- |
| Appliance | One LXC container | Serves the interface and the CLI's API, signs you in with Proxmox VE users, runs Headlamp, creates and upgrades the management cluster, updates itself. | 9 GiB of disk |
| Management cluster | One, three or five Talos VMs | Runs Cluster API, its providers and the Kubehenge controller. It creates, scales, upgrades and repairs your clusters, and runs no workloads of yours. | 4 vCPUs, 4 GiB and 32 GB a node |
| Your clusters | VMs cloned from node OS templates | Run your workloads, with the Proxmox VE volume and node integration built in and the add-ons you pick. Each has its own Proxmox VE pool, user and token. | Set per cluster |
| Templates | VM templates on Proxmox VE | The node OS images clusters are cloned from, built by the appliance. | 12 GiB a build |

Each layer only creates and looks after the one below it. When the appliance is down, your clusters keep running, and the management cluster keeps repairing them. When the management cluster is down, your clusters keep running too, but nothing scales, upgrades or replaces failed nodes until it is back. [docs/architecture.md](docs/architecture.md) covers every component.

| Distribution | CNI | Node OS |
| --- | --- | --- |
| kubeadm | Cilium, Calico | AlmaLinux 10, Rocky Linux 10 |
| RKE2 | canal, Calico, Cilium | AlmaLinux 10, Rocky Linux 10 |
| k3s | flannel, Cilium, Calico | AlmaLinux 10, Rocky Linux 10 |
| Talos | flannel, Cilium, Calico | Talos Linux |

Kubehenge needs Proxmox VE 9. The end-to-end tests run each distribution with its own CNI and node OS. Every night they also run it with another pair from the table, in turn ([testing.md](docs/testing.md)). IPv6 and dual-stack are unsupported until a test passes on them. FIPS mode is supported on RKE2 with canal only ([templates.md](docs/templates.md#fips-mode)).

## Add-ons and sign-in

- **Add-ons per cluster:**
  - Rancher, with every Kubehenge cluster registered in it, and Headlamp.
  - CIS hardening, pod security with Kyverno, Istio, a Cilium Cluster Mesh and a load balancer.
  - Monitoring and logs.
  - Certificates from an ACME server or the cluster's own CA.
  - GitOps with Argo CD or Flux.
  - Backups with Velero to an S3 store, restored from the interface.
- **Cluster sign-in.** Each cluster can trust your OpenID Connect providers, set once for every cluster or per cluster. Tokens and certificates keep working beside them.
- **One Headlamp for every cluster.** The appliance's Headlamp opens every cluster you may see. Anyone who may download a cluster's admin kubeconfig is signed in to it as cluster-admin, unless the administrator switches that off.

## Getting started

Kubehenge installs as a small LXC container. On a Proxmox VE 9 node, as root:

```sh
curl -fsSLO https://github.com/kubehenge/kubehenge/releases/latest/download/install.sh
sh install.sh
```

The script checks everything it downloads against checksums it carries, creates the appliance container and prints its address. Sign in there with your Proxmox VE account. Set up the management cluster on the setup page it shows on first sign-in. The appliance looks after it from then on. Infrastructure-as-code users can create it with the same Terraform/OpenTofu module instead.

Build the VM templates clusters are cloned from (**Administration**, **Templates**), then create clusters. Step by step: [docs/install.md](docs/install.md).

## Documentation

| | |
| --- | --- |
| [Installing](docs/install.md) | requirements, the appliance, the management cluster |
| [Clusters](docs/clusters.md) | creating, scaling, upgrading and deleting clusters, add-ons, permissions |
| [Plugins](docs/plugins.md) | writing, checking and signing a plugin file |
| [AI assistants](docs/assistants.md) | connecting, limiting, approving and stopping assistants |
| [Upgrading](docs/upgrading.md) | the appliance, the management cluster and the clusters |
| [Uninstalling](docs/uninstalling.md) | removing clusters, the management cluster and the appliance |
| [Troubleshooting](docs/troubleshooting.md) | logs and the common failures |
| [Architecture](docs/architecture.md) | how it is built, and why |
| [VM templates](docs/templates.md) | the templates clusters are cloned from |
| [Testing](docs/testing.md) | the test tiers and what counts as supported |
| [Roadmap](docs/roadmap.md) | what comes next |
| [Releasing](docs/releasing.md) | how releases are built, signed and checked |
| [Changelog](docs/changelog.md) | what each release changed |

Contributions are welcome: [CONTRIBUTING.md](.github/CONTRIBUTING.md). Security reports go privately through [SECURITY.md](.github/SECURITY.md).

## Licence

[Apache-2.0](LICENSE).

Kubehenge is an independent project and is not affiliated with or endorsed by Proxmox Server Solutions GmbH. Proxmox is a registered trademark of Proxmox Server Solutions GmbH.

# Contributing to Kubehenge

Kubehenge creates, scales, upgrades and deletes Kubernetes clusters on Proxmox VE, with a distribution and add-ons chosen per cluster. It does for Proxmox VE what the vSphere Kubernetes Service does for vSphere and Magnum for OpenStack.

## Where things are

| Path | What |
| --- | --- |
| `README.md` | what Kubehenge is, for users |
| `docs/` | the user guides, the design (`architecture.md`, `templates.md`, `roadmap.md`, `releasing.md`, `testing.md`) and the changelog |
| `website/` | kubehenge.dev: the pages of `docs/` with a home page, built by `make website` (VitePress) and published from main |
| `management-cluster/` | the Terraform/OpenTofu configuration of the management cluster |
| `charts/kubehenge/` | the Helm chart the management cluster installs: Kubehenge's ClusterClasses and its controller |
| `cmd/kubehenge`, `pkg/` | the `kubehenge` command and the Go code it shares with the interface (`pkg/ui`) |
| `web/` | the interface's frontend, React and TypeScript, built by `make web` into `pkg/ui/dist` and embedded in the binary |
| `appliance/` | the appliance's install script and service units. `appliance/pve-entry/` is the optional entry in Proxmox VE's own interface |
| `test/integration/`, `test/e2e/` | the integration tier's assets and the API server it runs, with Cluster API's webhooks where a test asks. The end-to-end tests run against a Proxmox VE host |
| `scripts/` | the pinned tools `make test` needs, Go and Node among them (`tools.sh`), and the Python linters' lock file (`lint/`). The mirror of the module's OpenTofu providers that every `tofu` installs from (`providers.sh`). The pinned ko every image build runs (`ko.sh`). The image builds of capmox and the Add-on Provider for Helm (`provider-image.sh`) and the fixes they carry (`capmox-patches/`, `helm-addon-patches/`). The check of the Talos providers from Kubehenge's forks (`verify-providers.sh`) |
| `.github/` | CI on every pull request, fuzzing, the release workflows, issue templates, this guide and the security policy (`SECURITY.md`) |

## Working on it

`scripts/tools.sh <dir>` installs the pinned tools, Go, Node and uv among them. With them on PATH, `make test` runs every lint and unit test, as CI does on each pull request. `make fmt` formats what the checks would refuse. `make build` builds the `kubehenge` binary with the interface embedded.

A draft pull request runs no checks. Once it is ready for review, the checks and the end-to-end tests its changes need run on the tree that would land (`docs/testing.md`). The branch has to be up to date with main, and auto-merge squashes the pull request when every required check is green.

## Design

- **Cluster API underneath**, as in both of those:
  - `capmox` for Proxmox VE VMs
  - the upstream bootstrap and control-plane providers for kubeadm, RKE2 and k3s
  - Kubehenge's own forks of them for Talos
  - one tested ClusterClass per distribution
- **The management cluster is an appliance.** It runs Talos, Cluster API and Kubehenge, nothing else.
- **Always in every cluster:**
  - the Proxmox CSI plugin and cloud controller manager
  - a control-plane virtual IP
  - a CNI (the distribution's own unless another is chosen)
  - Traefik and the Gateway API
- **Add-ons chosen per cluster**, most as Helm charts through the Cluster API Add-on Provider for Helm:
  - Headlamp, monitoring, logs, backups, etcd snapshots and pod security
  - CIS hardening, Istio, Cilium Cluster Mesh, a load balancer, certificates and GitOps
  - Rancher (with Kubehenge's clusters registered in it)
- **Interface.** A separate web app, installed onto Proxmox VE as one appliance, signs in through the Proxmox VE API.
  - An optional entry in Proxmox VE's own interface leads to it, added only if the administrator says yes at install. The app never depends on it.
- **First run.** One Terraform/OpenTofu apply, or the appliance itself, stands up the management cluster.

Details and reasons: `docs/architecture.md`.

## Rules

- **Licence.** Everything is Apache-2.0, the optional Proxmox VE interface entry included. The entry copies none of Proxmox VE's code, and Apache-2.0 is compatible with Proxmox VE's AGPL-3.0.
  - Contributions are accepted under the same licence.
  - A new dependency carries one of the licences in `.github/dependency-review-config.yml`. Pull requests are checked against that list and for known vulnerabilities.
- **Proxmox naming.** "Proxmox" never appears in a product, component or domain name, and the Proxmox logo is never used. Refer to "Proxmox VE" by its full name, and never imply that Proxmox Server Solutions endorses this project.
- **Supported means tested.** A ClusterClass or add-on is supported once end-to-end tests in CI have created, scaled, upgraded and deleted a cluster with it on Proxmox VE (`docs/testing.md`).
- **Upstream first.** Kubehenge assembles and tests the maintained upstream Cluster API providers, charts and images rather than forking them. Fixes that belong upstream go upstream.
- **Forks and own builds.** Talos's bootstrap and control-plane providers come from Kubehenge's own forks, whose releases `make verify-providers` checks. Sidero Labs' releases are on a Cluster API contract the core has removed, and lack the `TalosControlPlaneTemplate` a ClusterClass needs.
  - Until upstream releases carry their fixes, `capmox` and the Add-on Provider for Helm run Kubehenge's own builds (`scripts/capmox-patches/`, `scripts/helm-addon-patches/`). Details: `docs/architecture.md`.
- **Every kind of Proxmox VE setup.** Where a change cannot work on one of these, the interface or installer says so before it creates anything:
  - one node, or a cluster
  - directory, LVM, LVM-thin, ZFS, Ceph or NFS storage
  - no DHCP, VLANs, SDN, IPv6 or dual-stack
  - a proxy, no internet, or an API certificate from a private CA
- **Wording.** British English. Write "Terraform/OpenTofu", never either alone.
- **Comments.** A comment stays only for a platform or library workaround and what breaks without it, an outside rule (an API's contract, a protocol, a licence), or the reason a lint rule is off. It is one or two lines. Doc comments on functions, types and fields are left out, and a package comment is one line. A rule later changes must follow goes into a lint rule or a test, not a comment.

## Interface rules

These hold for the web interface, the installer and the CLI alike. The text rules are in `web/WRITING.md`.

- **Safeguards are on by default.** That covers etcd snapshots, backups, protection against deletion and certificate checks. When a safeguard needs input, fix that need and keep the safeguard on.
- **A default never stops the user.** No step blocks on a field the user did not touch.
- **Defaults come from the site.** Copying another cluster is the user's choice, and copied values are marked.
- **Input is checked where it is entered,** with the same figures as the final check.
- **What it says is what happens.** A button says whether it applies or only stages. A summary row matches what will be created. A count matches the items shown.
- **A risk never looks like a pass.** A change that replaces nodes or skips a check is shown as such and asks to be confirmed.
- **The interface and kubectl agree.** Every rule and check runs on the server, so it holds the same through the interface, kubectl, GitOps and the CLI.

## Code checks

Kubehenge is written with AI coding agents. Every change passes lint, unit tests and the end-to-end lanes its code needs before it merges.

- **Strictest checks.** Every linter, formatter and type checker runs at its strictest setting. A rule is switched off only where it contradicts another or the language's own conventions.
  - A single finding is suppressed only where the rule is wrong for that line. Either way the reason stands beside it.
- **CSS.** stylelint checks the interface's and the website's CSS, with a strict property order and logical properties (`web/stylelint.config.mjs`).
- **Accessibility.** The frontend's unit tests run axe over every page and dialog in its main states, and none may fail.
- **Spelling.** typos checks every file in British English. An American spelling passes only as an outside name, with its reason in `.typos.toml`.
- **Website.** Lighthouse CI checks the built site on each pull request that changes it (`make website-check`, limits in `website/lighthouserc.cjs`).
- **Changelog.** Put your lines in `docs/changes/<branch>.md` and leave `docs/changelog.md` alone, so pull requests never conflict. A release folds the files into its section (`make changelog VERSION=<version>`).
  - Each line goes under one of `### Before you upgrade`, `### Added`, `### Changed`, `### Fixed`, `### Removed`, `### Security` or `### Internal`. Internal lines (CI, tests, tooling, the website) stay out of the release notes.
  - Each bullet is one change, in one or two sentences and at most 200 characters. It says what changed for the reader, in their words. Backticks hold only what the reader types or reads, and labels are bold.
  - A line that changes nothing for a reader stays out, such as behaviour that stays the same, how a fix works inside or a retry count the user never sees.
  - A fix or change to something not yet released goes into that thing's Added line, not under Fixed, Changed or Removed.
  - A change that asks something of an upgrader (a setting to remove, a rebuild, a replaced node) goes under Before you upgrade, with what to do.
  - Detail goes into the docs, with a link written relative to `docs/changelog.md`, such as `clusters.md#machines`. `make test` checks the shape and that each link names a page in `docs/` and one of its headings (`scripts/changelog.sh check`).
  - A release adds one to five highlights to its section, after Before you upgrade (`docs/releasing.md`). A highlight says in plain words what matters most and never repeats a bullet.
- **Subjects.** Commit subjects are at most 72 characters. Pull request titles are at most 64, as the squash commit adds the number (`(#N)`). CI checks both.
- **Page dates.** The published site serves each page's fingerprint and the day its content last changed as `/pages.json`, and a deployment starts from it. Nothing is committed for it.
- **Links.** lychee checks the outside links of the README, `docs/` and the website every night (`make links`).
- **Logs escape what they carry.** Go code logs through `log/slog` and the controller through controller-runtime's zap in JSON. Both escape a value, so nothing a user sends can forge a log line.
  - The linters refuse the `log` package and zap's console output. CodeQL's log injection query is off on that account (`.github/codeql-config.yml`).

## Versions and digests

- **Newest versions.** Providers, charts and tooling track their latest release. A pin below latest carries the reason beside it.
  - Renovate (`renovate.json`) proposes every update in one pull request each week.
  - A version it cannot find on its own gets a `# renovate: datasource=… depName=…` comment on the line above. A download's SHA-256 goes on the line below its tag, so the two move together.
- **Pinned by digest.** Everything Kubehenge pulls or deploys (images, charts, manifests, OS images, downloads, tools) is pinned by its digest as well as its version. Renovate moves the two together.
  - Where a consumer takes only a version, Kubehenge gives it the digest too and makes it pull by the digest or check it.
  - Where the publisher's bytes change under a version, its signature is required instead. The few left with neither are named in `docs/architecture.md`.
  - An image that another release names for itself (Rancher's webhook, Fleet, shell and Turtles, the FRR of MetalLB's chart) has no Renovate comment. It moves only with that release, as Renovate's pull request for it says.
  - Calico's images and the Tigera operator move only with the tigera-operator chart. `renovate.json` holds them, and `scripts/renovate-refresh.sh` sets them to the chart's release.
- **Stale files on Renovate's branch.** The `renovate` workflow runs `make release-pins` and `scripts/renovate-refresh.sh` on each push to `renovate/**`. It commits what changed and starts `ci`, `codeql` and the pull request's scope of `e2e` again.
- **Release pins.** RKE2's, k3s's and Talos's releases are pinned in `pkg/provisioner/releasepins.txt`. Renovate raises the newest release named in its header.
  - A Talos pin holds the digests of the images its templates are baked from. CI checks it by its own content and Sidero's signature (`make verify-talos-pins`), never against a tag.
  - On that pull request, `make release-pins` (with `GH_TOKEN` set) adds every release published since, as a unit test requires. The `renovate` workflow runs it. Until then, the first CI run fails with `Talos <release> is not pinned`.
- **Chart versions.** A change to a chart in this repository raises its `version` by the next release.
  - The management cluster's Terraform/OpenTofu configuration installs the charts from their directories and passes each a digest of its files (`chartDigest`).
  - The Helm provider upgrades a release only when its chart version or values change. The digest makes it upgrade a chart changed without a new version.

## Signed releases

Each release publishes the appliance archive and `index.json`. The index lists every release's archive URL and SHA-256, expires two weeks later and is signed with Kubehenge's release key. The website publishes the latest index, signed again, every week.

The public keys are the lines of `pkg/release/release.pub`, built into every release. Appliances install nothing one of them has not signed, and never an older release. An expired index is taken with a warning.

The release workflow builds everything in a reusable workflow (`release-build.yml`, SLSA Build Level 3). It attests build provenance and SPDX SBOMs for every file and image. It signs the images with Sigstore and the index with the release key, then publishes the release once everything verifies. The steps are in `docs/releasing.md`.

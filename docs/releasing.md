# Releasing

A pushed version tag releases Kubehenge with no further step. CI checks the tag, then builds, tests, signs and attests everything. It checks the result as a user would and publishes the release.

## What a release is

| Asset | What it is |
| --- | --- |
| `kubehenge_<version>_linux_amd64.tar.gz` | The appliance, made of the `kubehenge` binary, the management-cluster module with its charts, the shared Headlamp and the service units. The chart runs the controller image by digest. |
| `kubehenge-cli_<version>_<os>_<arch>.tar.gz`, `.zip` for Windows | The `kubehenge` binary and the licence, for [your own computer](#the-command-line-for-your-computer): `linux_amd64`, `linux_arm64`, `windows_amd64`, `windows_arm64`, `darwin_amd64` and `darwin_arm64`. |
| `kubehenge-cli_<version>_all.mcpb` | An MCP bundle for an AI assistant's desktop app, such as Claude Desktop: a program holding the command line's `mcp` commands alone, for Linux and macOS on amd64 and arm64, and for Windows on amd64. It asks for the appliance's address. |
| `kubehenge_<version>_SHA256SUMS` | Checksums of the archives and of `install.sh`. |
| `install.sh` | The installer. It carries this release's version and archive checksum. |
| `index.json`, `index.json.sig` | Every published release with its archive's URL and checksum, when the index expires, and the signatures appliances check it against. |
| `kubehenge_<version>_linux_amd64.spdx.json` | The archive's SBOM (SPDX 2.3). It lists every file with its SHA-256. It also lists the Go modules of the `kubehenge` binary and Headlamp's server, the interface's npm packages and the module's OpenTofu providers, at their exact versions. |
| `kubehenge-cli_<version>.spdx.json` | One SBOM for the command line's archives and MCP bundle, with every file, Go module and npm package. |
| `kubehenge_<version>.intoto.jsonl` | The files' build provenance and the two SBOMs, as signed Sigstore bundles that verify from the file alone. |
| `ghcr.io/kubehenge/kubehenge:v<version>` | The controller image. |
| `ghcr.io/kubehenge/cluster-api-provider-proxmox:<capmox release>-<commit>` | The build of Cluster API's Proxmox VE provider (capmox), released only while the module uses one. It is built from the upstream release commit `capmox_build` names in `management-cluster/versions.tf`, with the fixes in `scripts/capmox-patches`. `scripts/provider-image.sh` builds it reproducibly and refuses an image whose digest differs from the module's. Anyone can rebuild it and compare. |
| `ghcr.io/kubehenge/cluster-api-addon-provider-helm:<release>-<commit>` | The build of the Add-on Provider for Helm that `helm_addon_build` names, with the fixes in `scripts/helm-addon-patches`. It is built and released as capmox's is. |
| `ghcr.io/kubehenge/proxmox-csi-controller:<release>-<commit>` | The build of the Proxmox CSI plugin's controller that `proxmox_csi_build` names, which the management cluster runs. Its fixes in `scripts/proxmox-csi-patches` let it detach a volume from a protected VM. The build runs their tests first. It is built and released as capmox's is. |

The Talos providers are not part of a Kubehenge release. The management cluster installs them from the releases of Kubehenge's forks, [cluster-api-bootstrap-provider-talos](https://github.com/kubehenge/cluster-api-bootstrap-provider-talos) and [cluster-api-control-plane-provider-talos](https://github.com/kubehenge/cluster-api-control-plane-provider-talos). Each fork signs and attests its own image and files.

## How it is built and signed

A pushed tag starts `.github/workflows/release.yml`. It calls `.github/workflows/release-build.yml` to build and sign the release, then checks and publishes it. The jobs run in this order, with `sign` and `sbom` side by side:

1. `gate` refuses to go on unless:
   - the tag is annotated, carries a signature GitHub verifies and matches the chart's `appVersion`
   - it names a commit of main with a verified signature
   - the pull request that landed that commit passed every check main's ruleset requires, on a head with the commit's tree
   - the newest finished full run of the end-to-end tests on main passed, on the tagged commit or on an earlier one. Each lane counts by its last try, as in a pull request ([testing.md](testing.md#retries-and-lost-runners)). The commits between may change only `charts/kubehenge/Chart.yaml`, `docs/changelog.md`, `docs/changes/` and what no end-to-end test uses: the two release workflows, their unit test and this page. A scheduled run counts. So does one dispatched by hand that ran each lane family at least as often as the newest scheduled run that was not cancelled. A family is a lane's name up to its first `+` or comma.
   - `docs/changelog.md` has a section for the version and `pkg/release/release.pub` is there.
2. `test` stops the release on a vulnerability published since the merge, in a Go module or an action (`make advisories`). The pull request ran every other test on this tree.
3. `build` pushes the four images and builds the archives, `install.sh` and `index.json`. The index is the previous release's signed index, checked against the release keys, with this release added. The new entry is marked `keepsMachines` when `scripts/keeps-machines.sh` finds nothing that cluster machines are made from changed since the previous release.
4. `sign` signs `index.json` into `index.json.sig` with the archive's `kubehenge` binary, which accepts only the keys it was built to trust. The release's only job that holds the key (the `release` environment's `RELEASE_KEY` secret), it checks out nothing and checks the archive against its checksum.
5. `sbom` writes the SPDX SBOMs of the appliance's archive, of the command line's archives and of each image with syft (`scripts/sbom.sh`, `scripts/syft.yaml`) and checks each lists what ships. For the appliance's archive that is everything the table above names, for the command line's archives the same but the providers, for an image its program's Go module and the base image's packages.
6. `attest` signs the images with Sigstore (keyless) and attests build provenance and the SBOMs ([below](#what-is-attested)). It alone holds the OpenID Connect token Sigstore signs against and runs no code but cosign (installed by its checksum) and the attest action.
7. `verify` checks everything from the files alone, as a user would, with `release-build.yml` at this tag as the builder. It checks the checksums, each file's provenance, the archives' SBOMs, and each image's provenance, SBOM and signature.
8. `publish` creates the release with every file and starts the website's workflow.
   - It publishes the release as the latest, with the changelog section as notes (opened before 1.0.0 by the README's alpha warning). Its links to docs pages go to kubehenge.dev (`scripts/changelog.sh notes`).
   - It remakes a draft a failed run left and never rewrites a published release.
9. `registry` lists the release in the [MCP Registry](#the-mcp-registry). A failure here leaves the release and the run as they are.

### Build level

This is SLSA Build Level 3 on GitHub Actions. The build runs in a reusable workflow on GitHub-hosted runners, used once. The certificate Sigstore issues therefore names `release-build.yml`, not whatever called it. A verifier that insists on it (`--signer-workflow`, `--certificate-identity`) gets that workflow's exact steps at the tag, which no caller can change. No build cache that another workflow's run could have written reaches the release.

### The index appliances read

An index expires two weeks after it is signed. Appliances still take an expired one and warn with its date. So whoever serves an appliance an old index can hold back a fix, and the warning is how the administrator notices.

A published release never changes, so its own `index.json` runs out. Appliances read the index at `https://kubehenge.dev/releases/index.json` instead. `.github/workflows/website.yml` signs it again every Monday, after each release and on every change to the website.

Its `Release index` job downloads the latest release's index, archive and provenance. It checks the provenance names `release-build.yml` at that tag. With the archive's `kubehenge` binary it checks the index against the release keys, renews its expiry (`kubehenge release renew`) and signs it. It is the website's only job that holds the key (the `release-index` environment's `RELEASE_KEY` secret) and checks out nothing. When it fails, the website is not published and the index already there stays until it expires.

### What is attested

| Subject | Attestations | Stored |
| --- | --- | --- |
| The archive | build provenance (SLSA v1), SBOM (SPDX 2.3) | on the repository, and in `kubehenge_<version>.intoto.jsonl` |
| Each command line archive | build provenance (SLSA v1), SBOM (SPDX 2.3) | on the repository, and in `kubehenge_<version>.intoto.jsonl` |
| `kubehenge_<version>_SHA256SUMS`, `install.sh`, `index.json`, `index.json.sig`, the two SBOMs | build provenance | on the repository, and in `kubehenge_<version>.intoto.jsonl` |
| Each of the four images | build provenance, SBOM, cosign signature | on the repository, and beside the image in ghcr.io |
| `index.json` | the release key's signature, `index.json.sig` | the release, and signed again on kubehenge.dev |

## Once, before the first release

1. Make the release key:

   ```sh
   kubehenge release keygen release.key
   ```

   It prints the public key. Commit it as `pkg/release/release.pub`. To replace the key later, see [Rotating the release key](#rotating-the-release-key).
2. In the repository's settings:
   - Create the environment `release`, deployable only from tags matching `v*`, with the secret `RELEASE_KEY` holding the contents of `release.key`.
   - Create the environment `release-index`, deployable only from `main`, with the same secret `RELEASE_KEY`.
   - Add a tag ruleset for `v*` that blocks updates and deletions. A released tag can then never be moved.
   - Turn on immutable releases (Settings, General, Releases). A published release's files and tag then never change, and GitHub attests the release itself.
   - Add the key you sign tags with to your GitHub account as a signing key. GitHub then verifies the tag's signature.
3. After the first release, make the `kubehenge`, `cluster-api-provider-proxmox`, `cluster-api-addon-provider-helm` and `proxmox-csi-controller` packages on ghcr.io public.

## The MCP Registry

The MCP server can be listed in the [MCP Registry](https://registry.modelcontextprotocol.io) as `dev.kubehenge/kubehenge`. Its entry is `appliance/mcpb/server.json`, and `scripts/registry-entry.sh` fills in each release's version, bundle address and checksum. A published version's entry can never be changed. `mcp-publisher status` can mark it deprecated or deleted.

Until the `release` environment has the secret `MCP_REGISTRY_KEY`, nothing is published. To set it up once:

1. Make a key, and add the TXT record it prints to `kubehenge.dev` itself:

   ```sh
   openssl genpkey -algorithm Ed25519 -out mcp-registry.pem
   echo "v=MCPv1; k=ed25519; p=$(openssl pkey -in mcp-registry.pem -pubout -outform DER | tail -c 32 | base64)"
   ```

2. Store the private key as the secret, then delete the file. A lost key is replaced by a new key and record.

   ```sh
   openssl pkey -in mcp-registry.pem -noout -text | sed -n '/priv:/,/pub:/p' | sed '1d;$d' | tr -d ' :\n' |
     gh secret set MCP_REGISTRY_KEY --env release
   rm mcp-registry.pem
   ```

Every later release then adds its version. If the job failed, run it again from the release's run while its files are still kept.

## Each release

1. In a pull request, set the version in `charts/kubehenge/Chart.yaml` (`appVersion`, and raise `version`). Fold the fragments in `docs/changes/` into the version's section of `docs/changelog.md` with `make changelog VERSION=<version>`.
   - The fold groups the lines by heading and leaves out `Internal`.
   - Replace its marker under `### Highlights` with one to five bullets on what matters most to users. `make test` refuses the section until then.
   - Read the section as one text. Merge bullets that repeat each other, and fold a fix to something this release adds into that thing's line.
   - The section becomes the release's notes, after the alpha warning. The release build refuses a tag while fragments remain.
2. The release pull request runs no end-to-end test. Once it is merged, main's checks have finished and the `e2e` job of the last nightly run on main has passed, tag main's commit and push the tag:

   ```sh
   git tag -s v<version> -m "Kubehenge <version>"
   git push origin v<version>
   ```

   The run does the rest ([above](#how-it-is-built-and-signed)). Appliances offer the release within minutes.

## Rotating the release key

Every build trusts each key in `pkg/release/release.pub` (one per line) and takes an index any of them signed. The sign jobs sign with `RELEASE_KEY` and, when it is set, `RELEASE_KEY_NEXT`, a line of `index.json.sig` each. So the key changes without stranding an appliance:

1. Add the new key:
   - Make it with `kubehenge release keygen` and add its public key as a second line of `release.pub`.
   - Give both environments, `release` and `release-index`, the secret `RELEASE_KEY_NEXT` holding it.
   - After the next release the index carries both signatures and the release trusts both keys.
2. Once the appliances you look after run a release that trusts the new key, make it `RELEASE_KEY` and delete `RELEASE_KEY_NEXT`. Remove the old key's line from `release.pub` and release again.

### When the old key leaks

Do not wait for appliances to catch up. Remove the old key from `release.pub` and the secrets at once and release. Appliances whose release trusts only the old key then stop seeing upgrades. They move on with `install.sh --upgrade` ([upgrading.md](upgrading.md)), which checks the archive against the checksum the script carries.

## Checking a release

Anyone can check a published release on a machine with the GitHub CLI and cosign. Run the commands from the root of a checkout of the tag, whose `management-cluster/versions.tf` supplies the image references.

```sh
gh release verify v<version> --repo kubehenge/kubehenge
gh release download v<version> --repo kubehenge/kubehenge --dir release
cd release
sha256sum -c kubehenge_<version>_SHA256SUMS
verify() {
  gh attestation verify "$@" --repo kubehenge/kubehenge \
    --signer-workflow kubehenge/kubehenge/.github/workflows/release-build.yml \
    --source-ref refs/tags/v<version> --deny-self-hosted-runners
}
for file in kubehenge_<version>_linux_amd64.tar.gz kubehenge-cli_<version>_* \
  kubehenge_<version>_SHA256SUMS install.sh index.json index.json.sig \
  kubehenge_<version>_linux_amd64.spdx.json kubehenge-cli_<version>.spdx.json; do
  verify "$file" --bundle kubehenge_<version>.intoto.jsonl
done
for file in kubehenge_<version>_linux_amd64.tar.gz kubehenge-cli_<version>_*; do
  verify "$file" --bundle kubehenge_<version>.intoto.jsonl --predicate-type https://spdx.dev/Document/v2.3
done
for image in ghcr.io/kubehenge/kubehenge:v<version> \
  "$(sed -n 's/^ *image *= *"\(ghcr.io\/kubehenge\/cluster-api-provider-proxmox@.*\)"/\1/p' ../management-cluster/versions.tf)" \
  "$(sed -n 's/^ *image *= *"\(ghcr.io\/kubehenge\/cluster-api-addon-provider-helm@.*\)"/\1/p' ../management-cluster/versions.tf)" \
  "$(sed -n 's/^ *image *= *"\(ghcr.io\/kubehenge\/proxmox-csi-controller@.*\)"/\1/p' ../management-cluster/versions.tf)"; do
  verify "oci://$image"
  verify "oci://$image" --predicate-type https://spdx.dev/Document/v2.3
  cosign verify "$image" \
    --certificate-identity https://github.com/kubehenge/kubehenge/.github/workflows/release-build.yml@refs/tags/v<version> \
    --certificate-oidc-issuer https://token.actions.githubusercontent.com
done
```

`gh release verify` checks GitHub's attestation of the published release, its tag and every file as they now stay. `make verify-providers`, from the same checkout, checks the Talos providers the tag pins the same way, against their forks' release workflows. Until the packages on ghcr.io are public, the image checks need a login (`docker login ghcr.io`). `index.json` should hold the previous releases unchanged and one new entry whose checksum matches `SHA256SUMS`.

## Verifying a release

`install.sh` checks what it downloads. The appliance installs only releases listed in an index signed with the project's release key. What is left to check yourself is the script.

The release workflow built each file and each image Kubehenge runs from the tagged source, on a GitHub-hosted runner (SLSA Build Level 3). Each carries signed build provenance and an SPDX SBOM. They are stored as GitHub attestations and, for the files, in `kubehenge_<version>.intoto.jsonl`.

With the [GitHub CLI](https://cli.github.com), for the release you install (`<version>` without the `v`):

```sh
gh release download v<version> --repo kubehenge/kubehenge --dir kubehenge-release
cd kubehenge-release
sha256sum -c kubehenge_<version>_SHA256SUMS
for file in install.sh kubehenge_<version>_linux_amd64.tar.gz; do
  gh attestation verify "$file" --repo kubehenge/kubehenge \
    --bundle kubehenge_<version>.intoto.jsonl \
    --signer-workflow kubehenge/kubehenge/.github/workflows/release-build.yml \
    --source-ref refs/tags/v<version> --deny-self-hosted-runners
done
```

The checksums prove the files are the ones the release lists. The attestation proves the release workflow built them, from this repository at that tag, with the steps in `release-build.yml`.

### The command line for your computer

The [releases page](https://github.com/kubehenge/kubehenge/releases) has `kubehenge` for Linux, Windows and macOS on amd64 and arm64. `darwin` is macOS, and `arm64` there is Apple silicon.

Download one archive and check it before you unpack it. Windows archives end in `.zip`.

```sh
gh release download v<version> --repo kubehenge/kubehenge \
  --pattern kubehenge-cli_<version>_darwin_arm64.tar.gz --pattern kubehenge_<version>.intoto.jsonl
gh attestation verify kubehenge-cli_<version>_darwin_arm64.tar.gz --repo kubehenge/kubehenge \
  --bundle kubehenge_<version>.intoto.jsonl \
  --signer-workflow kubehenge/kubehenge/.github/workflows/release-build.yml \
  --source-ref refs/tags/v<version> --deny-self-hosted-runners
```

The binaries carry no Apple or Microsoft signature. macOS quarantines what a browser downloads and then refuses to run it. Once the archive has passed the check, remove the mark with `xattr -d com.apple.quarantine kubehenge`.

### The SBOMs

`kubehenge_<version>_linux_amd64.spdx.json` lists every file in the appliance's archive with its SHA-256 and every package in it at its exact version. `kubehenge-cli_<version>.spdx.json` does the same for the command line's archives. A vulnerability scanner such as Grype or Trivy can read it. Add `--predicate-type https://spdx.dev/Document/v2.3` to the command above to check the SBOM attested to an archive instead of its provenance.

### The images

The images carry the same provenance and SBOM in the registry, and a Sigstore signature that cosign checks:

```sh
image=ghcr.io/kubehenge/kubehenge:v<version>
gh attestation verify "oci://$image" --repo kubehenge/kubehenge \
  --signer-workflow kubehenge/kubehenge/.github/workflows/release-build.yml \
  --source-ref refs/tags/v<version> --deny-self-hosted-runners
cosign verify "$image" \
  --certificate-identity https://github.com/kubehenge/kubehenge/.github/workflows/release-build.yml@refs/tags/v<version> \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

The Cluster API providers for Talos come from Kubehenge's forks ([architecture.md](architecture.md#what-the-run-creates)), each signed and attested by its own release workflow. The management cluster's nodes pull their images only with that signature. `make verify-providers`, from a checkout of the tag, checks their files and images against the digests the tag pins, with the GitHub CLI and cosign.

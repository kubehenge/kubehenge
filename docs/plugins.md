# Plugins

A plugin file is one YAML file that describes an add-on: its Helm charts, each pinned by digest, and the settings it asks for. Its publisher signs it. You can write, check and sign plugin files with the `kubehenge` command. Kubehenge does not install your own yet. Its official plugins get newer versions without a Kubehenge release ([below](#official-plugins-and-their-versions)).

## Start a file

```sh
kubehenge plugin new acme.podview
```

This writes `plugin.yaml`. Replace `TITLE`, `DESCRIPTION`, `LICENSE` and the chart with your own.

## The fields

| Field | What |
| --- | --- |
| `apiVersion`, `kind` | `kubehenge.dev/v1beta1` and `PluginFile` |
| `name` | `publisher.name`, in lowercase letters, digits and dashes. Names starting with `kubehenge.` are reserved |
| `version` | the plugin's version, such as `1.2.3` |
| `requires` | the Kubehenge versions it works with, such as `">=0.9.0"` or `">=0.9.0 <0.11.0"` |
| `title`, `description`, `license` | required |
| `homepage` | optional, an `https://` address |
| `addon.charts` | one or more charts: `release`, `namespace`, `repository` (`https://` or `oci://`), `chart`, `version` with its digest and optional `values` |
| `addon.resources` | optional `memory` and `cpu` the add-on needs |
| `addon.settings` | optional OpenAPI v3 schema of type `object`. A `$ref` must start with `#` |
| `addon.slot` | optional, `dashboard` |
| `addon.open` | the `service` and `port` the add-on opens at, required for a dashboard |

A version with its digest reads `1.2.3@sha256:` followed by 64 hex digits. For a chart in an OCI registry, it is the digest `helm pull` prints. For a chart in an HTTPS repository, it is the SHA-256 of the chart archive.

The release names and namespaces of Kubehenge's own add-ons are reserved, as are namespaces starting with `kube-`, `cattle-` or `kubehenge-`.

The sections `pins` and `provider` take the place of `addon` in official plugins only.

Kubehenge's chart bundles official plugins, which pin the charts and images of their add-ons: `kubehenge.argocd`, `kubehenge.cert-manager`, `kubehenge.flux-operator`, `kubehenge.headlamp`, `kubehenge.istio`, `kubehenge.kyverno`, `kubehenge.logs`, `kubehenge.metallb`, `kubehenge.monitoring`, `kubehenge.rancher` and `kubehenge.velero`. While one of these files is missing or damaged, clusters keep that add-on as it is, and **Add-ons wait** names the plugin.

A field Kubehenge does not know is refused with its name and line. A file is at most 1 MiB.

## Check it

```sh
kubehenge plugin check
```

Each fault is printed at its field, and the command exits non-zero. It needs the network and [Helm](https://helm.sh): each chart is fetched by its digest, its settings schema is checked, and every container image it renders with your values must carry a digest.

To check the file alone, without the network:

```sh
kubehenge plugin check --offline
```

## Sign it

Make a private key once and keep it secret:

```sh
openssl rand -base64 -out plugin.key 32
```

```sh
kubehenge plugin sign --key-file plugin.key
```

The command makes the offline check, writes the signature to `plugin.yaml.sig` and prints your public key. Publish the file and its signature together. `--key-file -` reads the key from standard input.

## Official plugins and their versions

The management cluster holds one `Plugin` object per official plugin in `kubehenge-system`. The controller makes it, with an empty `spec`.

Once a day the controller reads the signed index of official plugins, through your proxy, GitHub mirror and site CA where you set them. It keeps each accepted file in the management cluster. Kubehenge's chart bundles a version of each, which needs no download.

A newer version goes to one cluster first, in its upgrade window: the one with the fewest nodes, or the first in `spec.order`. Once its release is Ready there, the others take it. On that cluster Helm waits up to 5 minutes for the pods. If it is not Ready within 15 minutes, the version stops there and the others keep theirs. A major version waits for you. A version you hold with `hold` or `spec.version` goes to every cluster at once, without a trial.

Where the version a cluster should get cannot be read, was withdrawn or does not fit, the cluster keeps the one it runs, and your settings still reach it. A cluster on a withdrawn or unfitting version moves to a newer one once that is proven. A withdrawn version on trial leaves its first cluster for the proven one. Only switching the add-on off removes its release.

### In the web interface

**Plugins**, under More in Administration, lists each official plugin with its state and the versions your clusters run, and says when the index was last checked. Plugins that need you come first. **Update**, **Stay on** a version, **Take new versions**, **Retry** and **Roll back** do what the commands below do. Everyone signed in sees the page at `/administration/plugins`. Changing a plugin needs the rights that set up the management cluster.

### Commands

The commands use the management cluster's kubeconfig in `KUBECONFIG`.

```sh
kubehenge plugin list
```

```sh
kubehenge plugin show headlamp
```

| Command | What |
| --- | --- |
| `kubehenge plugin hold headlamp [VERSION]` | keeps one version, the one it runs unless you name another that Kubehenge knows |
| `kubehenge plugin unhold headlamp` | takes newer versions again |
| `kubehenge plugin rollback headlamp` | goes back to the version before and holds it |
| `kubehenge plugin retry headlamp` | tries the newest stopped version again, unless the plugin stays on a version |
| `kubehenge plugin update headlamp` | takes a version that waits for you, one cluster first |

### With kubectl or GitOps

```yaml
apiVersion: kubehenge.dev/v1beta1
kind: Plugin
metadata:
  name: kubehenge.headlamp
  namespace: kubehenge-system
spec:
  version: "1.0.0"
  automatic: false
  order: [default/staging]
```

| Field | What |
| --- | --- |
| `spec.version` | the version to keep. Empty takes newer versions |
| `spec.automatic` | `false` makes every newer version wait for you |
| `spec.order` | clusters to try a new version on first, as `name` or `namespace/name` |

The status shows the version in use, the step of a rollout and why one stopped:

```sh
kubectl -n kubehenge-system get plugins.kubehenge.dev kubehenge.headlamp -o yaml
```

To try a stopped or waiting version, name it:

```sh
kubectl -n kubehenge-system annotate plugins.kubehenge.dev kubehenge.headlamp kubehenge.dev/try=1.1.0
```

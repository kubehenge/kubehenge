### Fixed

- A cluster that lost a Secret of its spec gets it back with `kubehenge cluster restore-secrets` or **Restore Secrets…** in its **More** menu.
- The interface may now create the Secrets of a cluster's spec, so `cluster create --from` can restore them.
- A cluster's spec now keeps the credentials of its log outputs.
- `cluster create --from` names each Secret it cannot open, with what follows, and asks before going on, unless given `--yes`. `--without-secrets` is deprecated.
- Restore Secrets needs only the right to manage the cluster and puts back empty or damaged keys. The web page takes an offline key.
- A spec of an earlier cluster of the same name can be restored after one confirmation. The stored spec of the earlier cluster is kept beside the new one.
- A labelled Secret is kept whatever its name ends with, unless Kubehenge or another cluster uses the name. The download names the ones left out.
- A Secret lost by accident stays in the stored spec until it is back, or for a credential until it is removed through Kubehenge.

### Security

- A spec's sealed Secrets open under another name only for an offline key, an administrator or a manager of their cluster. Before, a copy of a spec was enough to run a new cluster on its keys.

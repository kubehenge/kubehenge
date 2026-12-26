### Fixed

- A cluster that lost a Secret of its spec gets it back with `kubehenge cluster restore-secrets` or **Restore Secrets…** on its Health tab.
- The interface may now create the Secrets of a cluster's spec, so `cluster create --from` can restore them.
- A cluster's spec now keeps the credentials of its log outputs.
- `cluster create --from` creates the cluster without a Secret it cannot open or may not make, and names it. `--without-secrets` is deprecated.
- Restore Secrets needs only the right to manage the cluster and puts back empty or damaged keys. The web page takes an offline key.
- A spec of an earlier cluster of the same name can be restored after one confirmation.
- A labelled Secret is kept whatever its name ends with, unless Kubehenge or another cluster uses the name. The download names the ones left out.
- A credential lost by accident stays in the stored spec until it is removed through Kubehenge.

### Security

- A Secret sealed in one cluster's spec no longer opens in the spec of another cluster. Before, someone with a copy of the spec could create a cluster that ran on the other's keys.

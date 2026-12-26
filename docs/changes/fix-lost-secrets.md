### Fixed

- A cluster that lost a Secret of its spec gets it back with `kubehenge cluster restore-secrets` or **Restore Secrets…** on its Health tab.
- The interface may now create the Secrets of a cluster's spec, so `cluster create --from` can restore them.
- A cluster's spec now keeps the credentials of its log outputs.
- `cluster create --from` no longer stops at a Secret it cannot open or may not make. It creates the cluster and names each one. `--without-secrets` is deprecated.
- Restore Secrets needs only the right to manage the cluster, puts back empty or damaged keys, takes an offline key on the web page, and restores from the spec of an earlier cluster of the name after one confirmation.
- A labelled Secret is kept whatever its name ends with, unless Kubehenge makes that name for the cluster or another cluster has it. The download names the ones left out.
- A credential lost by accident stays in the stored spec until it is removed through Kubehenge.

### Security

- A Secret sealed in one cluster's spec no longer opens in the spec of another cluster. Before, someone with a copy of the spec could create a cluster that ran on the other's keys.

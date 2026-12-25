### Before you upgrade

- Restore any Secret a cluster has lost before you upgrade. Afterwards download your saved cluster specs again, since the Secrets in older ones no longer open.

### Fixed

- A cluster that lost a Secret of its spec gets it back with `kubehenge cluster restore-secrets` or **Restore Secrets…** on its Health tab.
- The interface may now create the Secrets of a cluster's spec, so `cluster create --from` can restore them.
- A cluster's spec now keeps the credentials of its log outputs.

### Security

- A Secret sealed in one cluster's spec no longer opens in the spec of another cluster. Before, someone with a copy of the spec could create a cluster that ran on the other's keys.

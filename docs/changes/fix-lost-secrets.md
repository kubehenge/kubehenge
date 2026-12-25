### Fixed

- A cluster that lost a Secret of its spec gets it back with `kubehenge cluster restore-secrets` or **Restore Secrets…** on its Health tab.
- The interface may now create the Secrets of a cluster's spec, so `cluster create --from` can restore them.
- A cluster's spec now keeps the credentials of its log outputs.

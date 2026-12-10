### Fixed

- **Management cluster:** an apply or upgrade now names the clusters that are busy first, and the automatic upgrade waits until none is.
- **Management cluster:** restoring etcd while clusters are busy needs a confirmation, **Restore anyway** or `--yes`.

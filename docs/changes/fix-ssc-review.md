### Fixed

- **Talos upgrades:** the one-hour wait for etcd now keeps its start while other waits come and go. A machine that does not join or go within an hour fails the upgrade, naming it.
- **Busy clusters:** the refusal says what clears the busy state: unpause the cluster or remove the stale annotation. The automatic management upgrade raises a notice while it waits.
- **Cluster deletion:** the interface checks again that the cluster is not busy, and takes the deletion annotation back when the delete is refused.
- **Release pins:** the check on the pins ConfigMap covers only lines an update adds or changes, so a label edit or an old bad line no longer blocks it.
- **OIDC providers:** each all-clusters provider gets its own five seconds to answer the public-issuer check at a save.
- **Management settings:** a save made from outdated settings is now refused under the same lock that starts it.

### Fixed

- **CLI:** `cluster addon enable`, `disable` and `backup-schedule` are refused when the cluster changed after they read it, so another change is no longer undone. They say "the cluster changed meanwhile. Run the command again".
- **Etcd restore:** a restore is refused while a Talos node upgrade runs. While a restore runs, spec changes and Resume are refused, in the interface and for kubectl, which also refuse a delete and a node image rollout then.
- **Talos upgrade:** a node upgrade under way waits while a restore runs or the cluster is paused, and carries on after.
- **Delete:** `kubehenge.dev/allow-deletion` no longer lifts the refusal to delete a cluster that is restoring or upgrading a Talos node.
- **Node image rollout:** a rollout requested with kubectl is refused while the cluster is busy, as the interface does.

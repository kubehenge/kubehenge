### Changed

- **Blocked actions show before you start:** an action that cannot run now is off with its reason, such as "Upgrading to v1.37.2", instead of failing after the form.
- **Where:** template builds, the management cluster's apply, removal, upgrade, snapshots and restores, the appliance upgrade, and creating a cluster with no VM template.
- **Cluster actions:** scale, upgrade, pause, resume, delete, backup, restore and the etcd actions are blocked the same way.
- **Reasons:** each names the run in the way and links to it. The buttons return by themselves once it clears.
- **Palette:** Ctrl K lists each action once with the same reason, and the ones that are off last.
- **CLI:** `kubehenge cluster upgrade`, `scale`, `pause`, `resume`, `delete`, `backup`, `restore` and `etcd-snapshots take` print the reason and stop before asking anything.
- **Buttons that are off look off:** they are flat and dashed in every theme, not a faded fill.

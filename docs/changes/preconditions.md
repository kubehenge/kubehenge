### Changed

- **Blocked actions show before you start:** an action that cannot run now is off with its reason, such as "Upgrading to v1.37.2", instead of failing after the form.
- **Where:** template builds, the management cluster's apply, removal, upgrade, snapshots and restores, the appliance upgrade, and creating a cluster with no VM template.
- **Cluster actions:** scale, upgrade, pools, options, add-on changes, pause, resume, delete, backup, restore and the etcd actions are blocked the same way.
- **Reasons:** each names the run in the way and links to it. The buttons return by themselves once it clears.
- **Palette:** Ctrl K lists each action once with the same reason, and the ones that are off last.
- **CLI:** `kubehenge cluster upgrade`, `scale`, `pause`, `resume`, `delete`, `backup`, `restore` and `etcd-snapshots take` print the reason and stop before asking anything.
- **Buttons that are off look off:** one off for a stated reason is flat and dashed in every theme. It shows the reason on hover and on keyboard focus.
- **Wizard steps:** steps not yet reachable stay quiet, and Back is not shown on the first step.
- **Refused from every route:** the interface, the CLI and the API refuse a new cluster while the management cluster is busy or no Proxmox VE node answers.
- **Busy clusters:** a cluster that is upgrading or under another change refuses further changes with the reason. Pausing stays free.
- **Backups:** backing up and restoring wait while Velero does not answer.

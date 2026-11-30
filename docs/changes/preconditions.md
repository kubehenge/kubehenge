### Changed

- **Blocked actions are marked before you start:** building a template, applying, removing or upgrading the management cluster, and scaling, upgrading, pausing, resuming, deleting and the etcd actions on a cluster show off with the reason, such as "Management cluster upgrading" or "Run under way", instead of failing after the form is filled in. The same reason is in the Ctrl K palette, and the buttons return by themselves once it clears. `kubehenge cluster upgrade`, `scale`, `pause`, `resume` and `delete` print the reason and stop before they ask anything.

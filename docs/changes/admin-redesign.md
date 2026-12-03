### Changed

- **Administration layout:** every tab keeps forms and facts at one width with the action beside the value. Only tables use the full width.
- **Management settings:** Edit settings is its own page at `/administration/management/edit`, with a section list, the Apply button always in view and one reason when it is disabled. A node that does not answer is named under that node.
- **Management health:** the first fault has a primary Fix button. A reboot blocker shows once instead of on every node.
- **Templates:** builds are grouped by distribution and node OS, with their state, the clusters using them and one action per row.
- **Certificates:** the new source is one select with its description beneath.
- **Backups:** a disabled Save names the first problem. Buttons that open a form no longer end in dots.
- **Notifications:** the page lists the events it notifies on.
- **Activity:** empty lists say so in one line.
- **Administration tabs:** the Management tab shows the cluster's state, and the Appliance tab is hidden off an appliance. The side rail is compact on these pages.
- **Backups:** one state line gives the schedule, the last snapshot and the next run. Backup targets are edited on this tab and identity providers on the Management tab, each with its own Apply, so Edit settings no longer holds them. A stored key shows Replace instead of empty fields.
- **Settings:** options that switch something on are switches. A disabled Save names the first field to fill in.
- **Templates:** deleting a template needs its VM ID typed.
- **Certificates:** the page leads with Valid until, then a one-line CA status. The fingerprint and chain are folded away. The public address and the shared DNS-01 credential are edited in place.
- **Templates:** the build schedule is edited in place, Build now is one action, and a release is pinned from one Pin release field. Its digests are checked first and shown once pinned.
- **Notifications:** targets are listed once set and added from one Add target list with a type select.
- **Dialogs:** the state passphrase and deleting a credential are edited in place.
- **API tokens:** an Administration tab for administrators. Other users keep the link in the account menu.

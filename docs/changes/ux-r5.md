### Added

- **Menus and dialogs:** a button or menu item that is off now says why in text beside it, not only on hover. The create wizard says "Fill in Basics first" under its greyed steps.

### Changed

- **Create cluster:** Confirm says "Incomplete: key missing" when backups have no key, with the fix on the same step. Runs has a visible Hide button at narrow widths.
- **Upgrade review:** the Webhooks risk is shown once, at "Accept the risks". The stale-tab notice is a panel, and the first-run page is centred.
- **Machines:** the menu and the result heading both say "Stop new pods". Placement lists only the nodes the cluster uses.
- **Backups page:** the edit dialog drops its hint lines. A known cluster database timeout reads in our words, with the raw text under Detail.

### Fixed

- **Dialogs:** Restore and Delete backup open centred, not at the top. Ctrl K is left to the browser while a dialog is open.
- **Clusters:** long cluster names keep a usable Cluster column, and the sidebar cuts them with an ellipsis. The Backups edit dialog's groups are plain sections.

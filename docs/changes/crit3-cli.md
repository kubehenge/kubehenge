### Added

- **`kubehenge cluster create NAME`:** `--class`, `--version` and `--workers` build the wizard's request and the server fills in the rest.
- **`kubehenge cluster backup` and `restore`:** they make and restore a backup through the interface's calls.
- **`kubehenge cluster list`:** a REASON column gives the fleet's reason for a cluster that needs attention.
- **Options:** each dialog links to its docs section.

### Changed

- **`kubehenge cluster scale`, `pool set` and `pool delete`:** a pool may be named as the interface shows it, such as Workers. `pool delete` asks for `--yes`.
- **`kubehenge cluster upgrade`:** a version more than one minor ahead is refused before the checks and the question.
- **`kubehenge` help:** the root help says which sign-in each command takes and `cluster create` shows the smallest request.
- **`kubehenge` messages:** `login` names the user, an unknown flag points to the help and a declined prompt ends its line.
- **`kubehenge machine cordon`:** its help says "Stop new pods", as the interface does.
- **Cluster page:** Kubeconfig and Talosconfig say they are saved and give admin access, and Open run is smaller than the status.
- **Cluster page:** the tabs drop their shortcut numbers, so a tab's only number is its count.
- **Interface:** the theme button shows the theme, the palette says Create cluster and the fleet filter also matches a status.
- **Backups:** the dialog of a cluster without backups reads Set up backups.
- **Health, sign-in:** CPU use says cores, the token field says where to make a token and the demo says any user works.

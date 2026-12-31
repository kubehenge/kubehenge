### Fixed

- **Blocked buttons:** only one tip shows at a time. Hovering another blocked button hides the focused one's tip until the pointer leaves.
- **Review plan:** upgrade windows name the site's time zone, not UTC, when they name none of their own.
- **Automatic upgrades:** the management cluster's upgrade now waits while Kubehenge upgrades itself. Before, Kubehenge's own upgrade could be lost for that night.
- **Notifications:** after a restart, a slow release index no longer reports a waiting release as resolved and then warns of it again.
- **Upgrades:** while the first check for releases is still running, the page shows **Checking** instead of **Check failed**.
- **AI assistants:** the list of etcd snapshots now says why a snapshot was not taken. Before, the request vanished without a reason.
- **Start from:** picking a cluster while the page was still loading could give the new cluster schedules in UTC, not the site's time zone.
- **Backups:** a backup that Velero refuses before it starts now shows why, on the page, in the API and to AI assistants.

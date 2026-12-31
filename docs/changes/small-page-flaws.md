### Fixed

- **Blocked buttons:** only one tip shows at a time. Hovering a button hides the focused one's tip until the pointer leaves.
- **Review plan:** upgrade windows name the site's time zone, not UTC, when they name none of their own.
- **Automatic upgrades:** the management cluster's upgrade waits while Kubehenge's own is downloading, so that night's upgrade is no longer lost.
- **Notifications:** after a restart, a slow release index no longer reports a waiting release as resolved and then warns of it again.
- **Upgrades:** while the first check for releases is still running, the page shows **Checking** instead of **Check failed**.
- **AI assistants:** the etcd backups view now says why a snapshot was not taken. Before, the request just vanished with no reason.
- **Start from:** a cluster picked while the page was still loading could give the new one schedules in UTC instead of the site's zone.
- **Backups:** a backup that Velero refuses before it starts now shows why, on the page, in the API and to AI assistants.

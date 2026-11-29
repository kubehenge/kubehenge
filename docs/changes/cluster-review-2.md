### Changed

- The demo hands out a kubeconfig for each available cluster. A real cluster without one says it is not ready yet.
- A note on a download or the support bundle shows over the page and no longer pushes the tabs down.
- During an upgrade the header, Summary, list and sidebar show the version running now, and the target as "to vX". Talos clusters label Kubernetes and Talos apart.
- An upgrade run is titled "Upgrade Kubernetes to vX". Its page shows from and to and the time of each step, and the last step is called "Cluster ready".
- The Upgrade dialog always offers a list of versions. When none is newer it links to Templates, and it offers nothing while an upgrade runs. A second upgrade is refused while one runs, through kubectl as well.
- `kubehenge cluster upgrade` refuses a version that is no Kubernetes version, and writes dates like the interface: 12 Oct 2026.
- The etcd backups of a cluster with no snapshot yet say "None yet", and an unreadable volume is named. "Deleted on" in Backups reads "Expires", the name shows the backup's id under its title, and the last scheduled backup uses the browser's time zone.
- Demo clusters keep their own backup lists, and the staging cluster's history agrees with its summary.

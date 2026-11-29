### Changed

- The demo hands out a kubeconfig for each available cluster. A real cluster without one says it is not ready yet.
- A note on a download or the support bundle shows over the page and no longer pushes the tabs down.
- During an upgrade the header, Summary, list and sidebar show the version running now, and the target as "to vX". Talos clusters label Kubernetes and Talos apart.
- An upgrade run is titled "Upgrade Kubernetes to vX". Its page shows from and to and the time of each step, and the last step is called "Cluster ready".
- The Upgrade dialog always offers a list of versions. When none is newer it links to Templates, and it offers nothing while an upgrade runs. A second upgrade is refused while one runs, through kubectl as well.
- `kubehenge cluster upgrade` refuses a version that is no Kubernetes version, and writes dates like the interface: 12 Oct 2026.
- The etcd backups of a cluster with no snapshot yet say "None yet", and an unreadable volume is named. "Deleted on" in Backups reads "Expires", the name shows the backup's id under its title, and the last scheduled backup uses the browser's time zone.
- Demo clusters keep their own backup lists, and the staging cluster's history agrees with its summary.
- Scale shows the same checks as Review plan, and "Accept the risks" lists the risks it accepts. A cluster that is upgrading or replacing workers links to its running run.
- A backup is named by its id in the row, the dialog titles of backups, etcd snapshots and the etcd limit match their buttons, and a backup that cannot run gives one reason, not a stack. "1 Secret" no longer reads "1 Secrets".
- All node timeouts are in minutes, and an empty field says what it takes. The boot log dialog says once when the controller refuses a new read, and shows the log it has.
- The Machines and Health tables fit at 1440 pixels wide with the row menu in sight, condition names no longer break mid-word, and the pool names share one typeface.
- Pool menus say their changes are added to the plan, machine menus say they act at once, and Cordon reads "Stop new pods". Deleting a pool is no longer a red button, as nothing is deleted until the plan is applied.
- Health rows with no start time read "Ongoing", the Cluster API card names the default pool Workers and drops the object kind.
- The Options tab lists its groups as cards, says why the pod network and address families have no Edit, and the demo's site time zone is Europe/Zurich.
- Dialogs scroll their body, so Cancel and Add to plan stay in sight. The CIS and pod security dialogs state the effect once, and fold the list of pods.
- A plan for a paused cluster warns that nothing in it is carried out until the cluster is resumed, and `kubehenge cluster get` gives each worker pool a `label` beside its name, Workers for the default pool.

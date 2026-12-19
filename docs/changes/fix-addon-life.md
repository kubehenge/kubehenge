### Fixed

- **Monitoring:** switching it off and on again installs over its kept custom resource definitions instead of reporting `AddonConflict`. They are labelled before it uninstalls.
- **Add-ons:** a held chart update is released only by a change to settings that add-on uses, not by any setting of the cluster.
- **GitOps:** removing an engine waits while the cluster's kubeconfig is missing, instead of dropping the chart and leaving Applications stuck terminating.

### Changed

- **Docs:** the list of what stays after an add-on is switched off covers every add-on.

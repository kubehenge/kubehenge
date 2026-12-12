### Fixed

- **Add-ons:** switching on monitoring, logs, backups, Istio or Rancher with Kyverno enforcing updates its pod security exemption at once, not when the upgrade window opens.
- **Monitoring:** only the custom resource definitions its chart ships, and none of another Helm release, are labelled as its own before it goes.
- **Monitoring:** switching it off while the cluster's API does not answer waits for it, and no longer blocks the cluster's other add-on changes.

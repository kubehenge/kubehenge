### Fixed

- **Add-ons:** switching on monitoring, logs, backups, Istio or Rancher with Kyverno enforcing updates its pod security exemption at once, not when the upgrade window opens.
- **Monitoring:** only the custom resource definitions its chart ships, and none of another Helm release, are labelled as its own before it goes.

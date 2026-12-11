### Added

- **CLI:** `kubehenge cluster health NAME` prints a cluster's verdict, what needs attention, its failed runs and its warning events.
- **Support bundle:** it holds the upgrade journal and status, the Kubehenge and Proxmox VE versions, and every Cluster API provider's log.
- **Interface:** Report a problem is also offered on the Health view of a degraded or stuck cluster.

### Fixed

- **Management cluster errors:** the interface and the CLI say whether it refused, was not trusted, refused the credential, denied the account or timed out, with the next step.
- **Report a problem:** a saved-settings finding no longer hides a newer failed run's report.
- **Docs:** the bundle text says a log can still hold a secret, so read it before sharing.

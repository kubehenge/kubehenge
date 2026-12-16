### Added

- **CLI:** `kubehenge cluster health NAME` prints a cluster's standing as the Health page ranks it, what needs attention and its failed runs. It exits 2 unless the cluster is healthy.
- **Support bundle:** it holds the Kubehenge and Proxmox VE versions and every Cluster API provider's log. The management bundle also holds the newest 32 MiB of the upgrade journal and status.
- **Interface:** Report a problem is also offered on the Health view of a degraded or stuck cluster.

### Fixed

- **Management cluster errors:** the interface and the CLI say whether it refused, was not trusted, refused the credential, denied the account or timed out, with the next step.
- **Policy denials:** an admission policy's refusal of a management cluster request is shown in its own words, not as a missing right.
- **Report a problem:** a saved-settings finding no longer hides a newer failed run's report.
- **Docs:** the bundle text says a log can still hold a secret, so read it before sharing.

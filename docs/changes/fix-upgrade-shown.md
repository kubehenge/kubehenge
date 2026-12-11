### Fixed

- **Upgrades:** the interface and `kubehenge cluster list` show the version the machines run, `from -> to`, for an upgrade made with kubectl or GitOps too.
- **Upgrades:** a second minor step waits until the control plane has reached the first. An upgrade that has not made a new machine yet can be withdrawn.
- **Upgrades:** refusing a lower version now says that Kubernetes cannot go back and a backup restores the older version.

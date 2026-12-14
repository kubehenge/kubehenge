### Added

- **CLI:** `cluster credential list`, `set` and `delete` manage a cluster's typed credentials as the interface does. Values come from a file or standard input, never from a flag.
- **Automatic upgrades:** **New token** and `appliance management-upgrades --new-token` replace the API token in place. The old one is deleted only once the new one signs in.
- **GitOps:** **New key** and `cluster gitops rotate-key NAME` replace a cluster's deploy key. They show the new public key and wait until the repository takes it.

### Fixed

- **Automatic upgrades:** a new token is refused while an apply or upgrade runs, with the reason shown on the disabled button. A leftover token no longer blocks the next one.

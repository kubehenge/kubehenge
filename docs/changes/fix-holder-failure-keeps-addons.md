### Fixed

- **Volume snapshots:** a holder VM that cannot be made, such as on a node that is down, no longer stops the cluster's add-ons or readiness. The failure is reported and retried.

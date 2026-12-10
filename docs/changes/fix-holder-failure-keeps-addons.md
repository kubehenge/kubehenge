### Fixed

- **Volume snapshots:** a holder VM that cannot be made, for example on a node that is down, no longer stops the cluster's add-ons, certificate waits and readiness. The failure is reported and tried again.

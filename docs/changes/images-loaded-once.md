### Before you upgrade

- Applying the management cluster with this release replaces the machines of every RKE2 and k3s cluster once.

### Fixed

- **RKE2 and k3s:** a restarted node no longer imports its images again, so it is back minutes sooner. With one control plane, so is the cluster's address.

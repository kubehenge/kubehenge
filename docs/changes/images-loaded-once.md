### Before you upgrade

- Applying the management cluster with this release replaces the machines of every RKE2 and k3s cluster once.

### Fixed

- **RKE2 and k3s:** from Kubernetes 1.35.11, 1.36.7 and 1.37.3 on, a restarted node no longer imports its images again and is back minutes sooner. So is a single control plane's address.

### Before you upgrade

- Applying the management cluster with this release replaces the machines of every RKE2, k3s and Talos cluster once, and those of kubeadm clusters with CIS hardening.

### Fixed

- **Idle shells:** exec, attach and port-forward sessions now stay open for four idle hours on Talos and with CIS hardening. They ended after five minutes.
- **RKE2 and k3s:** from Kubernetes 1.35.11, 1.36.7 and 1.37.3 on, a restarted node no longer imports its images again and is back minutes sooner. So is a single control plane's address.

### Fixed

- **RKE2:** the metrics server's liveness probe waits 5 seconds for an answer instead of 1, so a busy Proxmox VE host no longer restarts a healthy pod.

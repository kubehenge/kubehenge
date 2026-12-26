### Fixed

- **Recover** on a k3s cluster whose API still answers now removes each replaced control plane from etcd, so the API no longer stops.
- A **Recover** that a controller restart cut off now finishes, and no longer says that etcd was restored.

### Fixed

- **Restore:** the admission webhook now refuses a different etcd restore request while one is unfinished, as the interface does, so a restore asked for with kubectl or GitOps can no longer leave the cluster paused.

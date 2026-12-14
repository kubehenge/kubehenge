### Fixed

- **Restore:** the admission webhook now refuses a different etcd restore request while one is unfinished, as the interface does. Restores through kubectl or GitOps can no longer pause the cluster.

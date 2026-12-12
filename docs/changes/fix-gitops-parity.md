### Fixed

- **GitOps:** with kubectl or the CLI, switching GitOps on or changing its repository or credentials needs the right to get the cluster's `<name>-kubeconfig` Secret, as in the interface.

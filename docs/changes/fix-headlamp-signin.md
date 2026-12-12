### Fixed

- **Interface:** Headlamp's open watch, log and exec streams close once a user loses the right to the cluster's kubeconfig. The kept sign-in goes with them.
- **Interface:** Headlamp's kept sign-in is dropped on the first 401 and when the cluster leaves Headlamp's list, so the next request signs in afresh.
- **Interface:** reads of a workload cluster follow a changed API server address or CA, even when the token stays the same.
- **Interface:** a damaged deploy key no longer hides a cluster's GitOps keys. They show "Key unreadable" in place of the key.

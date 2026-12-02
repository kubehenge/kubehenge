### Fixed

- **Failed management cluster runs:** when a run fails on a hook Job, the log ends with why. It holds the last 50 lines of each failed or running Job's pod, each Cluster API provider that is not ready with its version and conditions, and the latest warnings. The error line names the provider or condition that held it up. If the cluster's API does not answer, the log says so in one line.

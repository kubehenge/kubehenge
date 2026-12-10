### Fixed

- **CLI:** `cluster addon enable`, `addon disable`, `backup-schedule` and `pool set` with a machine size no longer overwrite a change made in the interface or through GitOps while they ran. They send the generation they read, and a cluster that changed meanwhile ends the command with a line saying to run it again.

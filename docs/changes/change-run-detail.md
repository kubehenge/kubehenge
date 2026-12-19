### Added

- **Machines of a change:** each machine step of a run's page lists its machines with node, state, reason and age, with their events, and its info mark says in what order they are replaced.

### Changed

- **A run before its machines:** a change shows a "Start rollout" step between Accepted and the machine steps. It names what the cluster waits for until its topology carries the change.
- **A run's events:** they stand in the order they were first seen. A repeat updates its own line instead of jumping to the end.

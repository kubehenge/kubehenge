### Changed

- **Tests:** the workload test waits for a removed worker's Machine to be gone before it goes on, so the upgrade's second control plane no longer boots beside the worker's VM. This cuts the runner's peak memory in the RKE2 machines lane.

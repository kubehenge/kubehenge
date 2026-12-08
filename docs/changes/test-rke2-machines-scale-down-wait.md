### Changed

- **Tests:** the workload test waits for a removed worker's Machine to be gone before it goes on, and the guests of the tests with balloons drop their page cache from 4 GiB of available memory, not 2 GiB. Both cut the runner's memory dips in the RKE2 machines lane.

### Fixed

- **Machine creation:** a machine's cloud-init ISO goes to the bootstrap storage, so a cluster whose workload storage allows ISO content no longer gets random 403 errors.

### Changed

- The upgrade dialog and **Review plan** show the last backup and the health problems, and a node is not told twice.
- **Review plan** names the pods Pod Security would refuse when a change starts to enforce it.

### Fixed

- A draining machine names the pods that hold it, their disruption budget and when the drain times out.
- A cluster mid-upgrade shows both Kubernetes versions and says **Upgrade running**, and rebooting an only control plane warns that the API stops.

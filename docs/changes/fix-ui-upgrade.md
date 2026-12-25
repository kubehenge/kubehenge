### Changed

- The upgrade dialog and **Review plan** show the last backup, and name the health problems and the pods Pod Security would refuse. A node is no longer told under both **Health** and **Nodes**.

### Fixed

- A draining machine names the pods that hold it, their disruption budget and when the drain times out.
- A cluster mid-upgrade shows both Kubernetes versions and says **Upgrade running**, and rebooting an only control plane warns that the API stops.

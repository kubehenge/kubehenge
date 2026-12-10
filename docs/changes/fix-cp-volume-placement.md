### Fixed

- **Local storage:** in a cluster with no workers, a new control plane now goes to a node whose volumes have no control plane running. The `VolumesWithoutWorker` condition reports any left without one.

### Fixed

- **Local storage:** in a cluster that asks for no workers, a new control plane now goes to a node whose volumes have no control plane running, so a control-plane roll no longer leaves a volume on a node without one. A node that is down or full is passed over, and the `VolumesWithoutWorker` condition reports it.

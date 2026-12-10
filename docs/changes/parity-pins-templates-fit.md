### Fixed

- **Release pins:** the API server refuses an edit of the `kubehenge-release-pins` ConfigMap with a malformed line, a Talos pin or a dropped pin in use, and refuses deleting it while a pin is in use.
- **Clusters:** creating a cluster, or changing its node OS or version, is refused through kubectl and GitOps when its VM template does not exist, in the interface's words.
- **Clusters:** creating a cluster whose machines no node can hold, or whose disks exceed thick storage, is refused through kubectl and GitOps in the interface's words.

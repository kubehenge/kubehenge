### Fixed

- **Release pins:** the API server refuses an edit of the `kubehenge-release-pins` ConfigMap that holds a malformed line or a Talos pin, or that drops a pin a cluster runs, and refuses deleting it while a cluster runs a pin. Readers skip a line that does not read.
- **Clusters:** creating a cluster, or changing its node OS or version, is refused through kubectl and GitOps when its VM template does not exist, in the interface's words.
- **Clusters:** creating a cluster whose machines no node can hold, or whose disks exceed thick storage, is refused through kubectl and GitOps in the interface's words.

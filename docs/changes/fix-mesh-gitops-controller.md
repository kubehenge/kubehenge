### Fixed

- **Cluster Mesh:** a failing mesh step no longer stops the cluster's other add-ons.
- **Cluster Mesh:** switching the mesh off on a cluster that cannot be reached keeps the record that its mesh objects are still to be removed.
- **Cluster Mesh:** the namespace's mesh CA goes once no cluster there has the mesh on.
- **Cluster Mesh:** a Cilium cluster id that another cluster of the namespace holds is refused, whether it comes from kubectl, GitOps or the interface.
- **GitOps:** a rotated repository credential reaches the cluster within half a minute, and a missing token names its Secret.

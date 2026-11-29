### Changed

- The wizard shows memory in GiB, and a worker's memory and cores follow the chosen add-ons' minimum, rounded up to a whole GiB, until edited. GiB values show without trailing zeros. Next refuses less than that minimum.
- Register with Rancher starts ticked where the wizard shows a Rancher, and unticked where it would ask for details the user may not have.
- A kubeadm cluster starts with Cilium as its pod network. The load-balancer addresses are disabled while the load balancer is None, except on k3s.
- Where the wizard says backups need a key, it says where to set it and links to Administration. Confirm has an Enter a key button for Velero.
- Nodes that are not reachable cannot be newly chosen as placement. One already chosen stays shown with its state.
- Next and Back open the step at its top, with focus on its heading.
- A cluster started from another of a different distribution keeps its Kubernetes version, as the source runs it.
- The Distribution field explains kubeadm, RKE2, k3s and Talos.
- An empty registry mirror, label or taint row is left out, where an empty worker label asked for a key.
- Certificates and GitOps cards follow the other add-ons' layout. A field's help icon keeps to the right edge of its label column.
- The wizard card runs to the same right edge as the other pages on wide screens. Add identity provider keeps clear of its box, Copied from notes sit under their field, and the demo's refusal shows on Confirm only.

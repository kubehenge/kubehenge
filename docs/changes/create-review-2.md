### Changed

- **Memory:** the wizard shows it in GiB. A worker's memory and cores follow the add-ons' minimum, in whole GiB, until edited, and Next refuses less.
- **Register with Rancher:** it starts ticked where the wizard shows a Rancher, and unticked where it would ask for details the user may not have.
- **Pod network:** a kubeadm cluster starts with Cilium.
- **Load balancer:** its addresses are disabled while the load balancer is None, except on k3s.
- **Backup key:** where the wizard says backups need a key, it says where to set it and links to Administration. Confirm has an Enter a key button for Velero.
- **Placement:** nodes that are not reachable cannot be newly chosen. One already chosen stays shown with its state.
- **Steps:** Next and Back open the step at its top, with focus on its heading.
- **Start from another cluster:** one of a different distribution keeps its Kubernetes version, as the source runs it.
- **Distribution:** the field explains kubeadm, RKE2, k3s and Talos.
- **Empty rows:** an empty registry mirror, label or taint row is left out, where an empty worker label asked for a key.
- **Layout:** Certificates and GitOps cards follow the other add-ons' layout, and a field's help icon keeps to the right edge of its label column.
- **Wide screens:** the wizard card runs to the same right edge as other pages. Copied from notes sit under their field, and the demo's refusal shows on Confirm only.

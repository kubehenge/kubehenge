### Added

- **Add pool:** refuses a pool the node addresses cannot hold, at the field, and the server refuses it too. More workers than the nodes' free memory takes are a warning. It shows the labels and taints the pool takes from the cluster.
- **Pool names:** `control-plane` is refused as a pool name in the web interface and the admission webhook.
- **Plan:** each change in Review plan can be removed, and Discard asks first. A new pool reads as one pool with the machines it adds.
- **Confirmations:** Upgrade anyway, Apply now and the kubeconfig download each ask first and say what they do.
- **Timeouts:** pool and control plane timeouts are number fields in minutes, with a range.

### Changed

- **Review plan:** the machine effect shows per change. A limit that cannot be met stops Apply, and webhook findings show in full.
- **Plan bar:** the staged bar stays at the bottom of the window and no longer pushes the page down.

### Changed

- **A crash-looping application pod** no longer turns a cluster's verdict to Degraded while its nodes, control plane and add-ons are ready. The pod stays listed under what needs attention.
- **A cluster with no machine health checks**, or with most of its control plane on one Proxmox VE node, shows a warning and reads Degraded instead of healthy. The Health tile for no checks no longer shows a green tick.
- **`kubehenge cluster list`** gives a provisioned cluster the word the interface shows: Degraded, Updating or Unreachable.
- **Administration, Management cluster:** Ready for reboot reads "Some wait" while a node waits, and the Proxmox VE API line reads "Nodes not reachable" while a node does not answer.
- **The Backups tab** says "No snapshots yet" for a cluster with no backup keys, in place of an error chain.
- **The Health tab** keeps the control plane's and the cluster's raw conditions behind Details.

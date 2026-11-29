### Changed

- **A crash-looping application pod:** it no longer turns a cluster's verdict to Degraded while its nodes, control plane and add-ons are ready. The pod stays listed under what needs attention.
- **Cluster warnings:** a cluster with no machine health checks, or with most of its control plane on one Proxmox VE node, shows a warning and reads Degraded.
- **`kubehenge cluster list`:** a provisioned cluster gets the word the interface shows: Degraded, Updating or Unreachable.
- **Administration, Management cluster:** Ready for reboot reads "Some wait" while a node waits. The Proxmox VE API line reads "Nodes not reachable" while a node does not answer.
- **Backups tab:** a cluster with no backup keys says "No snapshots yet", in place of an error chain.
- **Health tab:** the control plane's and the cluster's raw conditions stay behind Details.

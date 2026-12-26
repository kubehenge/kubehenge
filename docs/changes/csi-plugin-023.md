### Before you upgrade

- Remove `cluster_datastore_allocate` from your module variables, and `datastoreAllocate` from each cluster's `csi` variable. Every cluster now runs the newest CSI plugin.

### Changed

- Every cluster runs the Proxmox CSI plugin v0.23.0. It needs no `Datastore.Allocate` on the cluster's storage.

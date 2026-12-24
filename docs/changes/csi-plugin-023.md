### Before you upgrade

- Remove `cluster_datastore_allocate` from your settings. It and the CSI release option are gone, as every cluster runs that release without `Datastore.Allocate`.

### Changed

- Every cluster runs the Proxmox CSI plugin v0.23.0. It needs no Datastore.Allocate on the cluster's storage.

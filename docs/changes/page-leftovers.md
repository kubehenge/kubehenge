### Changed

- **Restore dialog:** it lists every namespace the backup holds, deleted ones too, and shows the size of its volumes where known.
- **VM templates:** one **Build template** button. **Rebuild all** in its dialog replaces **Build now**.
- **Pin release:** RKE2 and k3s releases are chosen from a list. **Other…** takes one the list does not have.

### Fixed

- **Templates:** a past build whose template was deleted no longer says new clusters can use it.
- **Health:** fault details start in one column when a title is long.
- **Add-ons:** the memory figure of an add-on that is not chosen is greyed.
- **Creating a cluster:** Confirm shows etcd snapshots without opening **Defaults**.
- **GitOps:** switching it on and off again now says that nothing has changed.

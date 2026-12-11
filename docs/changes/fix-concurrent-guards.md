### Fixed

- **Workers:** deleting a worker twice, or from two places at once, now shrinks its pool once. A second request is refused as already being deleted.
- **Clusters:** a cluster being deleted now refuses every change through the API, not only in the interface. Deleting a cluster made again under the same name leaves the new one.
- **Backups:** a restore or backup is refused while another of the cluster runs. So is a restore of a backup being deleted, and deleting a backup a restore reads.
- **Release pins:** two administrators adding or removing pins at once no longer see a "cluster changed" error.

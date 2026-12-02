### Added

- **Machine actions:** Replace and Delete are off on a paused or upgrading cluster, and Replace on a control-plane node of a cluster with fewer than 3. The menu says why and the API refuses the same.
- **Upgrade header:** the Upgrade button shows before it opens that no newer version or VM template exists, with a link to Templates.
- **Paused cluster:** a Paused badge in the header, with a line on what waits.
- **Upgrade dialog:** shows the running and the planned version apart.
- **Reasons:** Add pool, Unpin and a template's Delete show why they are off as text, not only as a tip.
- **Backup key:** Add-ons warns where a key is missing, and Confirm fixes backups and etcd snapshots by the same button.

### Fixed

- **Appliance export:** an install with only the backup volume can export and import too, and is reminded to export. Import then recovers from the volume.
- **Import:** it carries the apply count, so the apply after an import is no longer refused as older than the management cluster.
- **Setup:** where a management cluster already runs, the review and the installer say to restore it and no longer advise removing what it uses.
- **State file:** a cut-short state is named as such, not blamed on the passphrase, and the copy OpenTofu keeps is offered when it can be read.

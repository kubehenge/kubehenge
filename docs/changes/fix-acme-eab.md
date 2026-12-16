### Fixed

- **ACME:** a changed external account binding for the same directory now registers the account again on the next order. Before, it was saved but never used until ACME was switched off and on.

### Added

- **Troubleshooting:** the page says how to revoke a leaked module token, by deleting it in Proxmox VE and applying the management cluster again.

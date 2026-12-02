### Added

- **API tokens:** the user menu has an API tokens page, and `kubehenge token list`, `create` and `revoke` do the same. They list, create and revoke the signed-in user's own Proxmox VE API tokens. A new token is privilege-separated and expires after a year unless told otherwise. Its secret shows once. A login made with a token sees the page read-only.

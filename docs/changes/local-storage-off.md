### Fixed

- `template create` and `template refresh` work where `local` cannot take the downloaded image: they pick the only storage that can, or ask for `--import-storage`.
- The installer says where in Proxmox VE to allow containers or templates when no storage takes them.

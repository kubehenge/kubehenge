### Changed

- Template builds send each ISO image's SHA-256 with its upload, so Proxmox VE checks the file.
- A template build refused for a missing import storage now says to choose another, or to pass `--import-storage`.

### Changed

- Repeated failed sign-ins or passphrases wait 1 s to one minute, counted down, not up to 15 minutes. The wait of a whole address spares who has signed in from there.
- A new API token has your own rights and shows its expiry date. Choose **Own rights**, or `--same-privileges=false`, for one that starts with none.
- A local release archive needs no `--sha256` when the release's `SHA256SUMS` file is beside it.

### Fixed

- A later certificate error no longer locks you out of the interface or Headlamp. This holds after one visit to the upgraded interface with a valid certificate.
- Headlamp takes changes and exec behind a reverse proxy that rewrites `Host`, at the public address.
- A sign-out on a full disk is saved once there is space, and says so until then.

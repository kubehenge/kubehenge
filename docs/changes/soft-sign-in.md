### Changed

- After repeated failed sign-ins or wrong passphrases, a try waits from 1 s to one minute, counted down, instead of being refused for up to 15 minutes.
- A new API token has your own rights and shows its expiry date. Choose **Own rights**, or `--same-privileges=false`, for one that starts with none.
- A local release archive needs no `--sha256` when the release's `SHA256SUMS` file is beside it.

### Fixed

- A later certificate error no longer locks the browser out of the interface or Headlamp. Kubehenge now clears the HTTPS rule it had set.
- Headlamp takes changes and exec behind a reverse proxy that rewrites `Host`, at the public address.

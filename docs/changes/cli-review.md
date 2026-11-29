### Changed

- **`kubehenge template`:** takes the API token from `--token-file` as well as `KUBEHENGE_PROXMOX_TOKEN`, as `kubehenge login` does.
- **`kubehenge diagnose NAME`:** downloads the interface's bundle as the signed-in user, or reads the management cluster with `--kubeconfig` and `-n`. It no longer takes `<namespace>/<cluster>`.
- **Help screens:** `-h, --help` and `--yes` show without `[=true|false]`, and `kubehenge completion` is described in Kubehenge's words.
- **Release commands:** `release keygen`, `sign`, `index` and `renew` are left out of the help. They still run.
- **Wrong arguments:** a command says what it takes and prints its usage line. `kubehenge login` refuses an address that is none before it looks at the credentials.
- **`kubehenge serve`:** each flag has one short sentence. The detail is in `kubehenge serve --help` and the docs.

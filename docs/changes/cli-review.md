### Changed

- `kubehenge template` takes the API token from `--token-file` as well as `KUBEHENGE_PROXMOX_TOKEN`, as `kubehenge login` does, and its help says so.
- `kubehenge diagnose NAME` downloads the interface's bundle as the signed-in user, or with `--kubeconfig` and `-n` reads the management cluster. It no longer takes `<namespace>/<cluster>` or reads `KUBECONFIG`.
- Help screens show `-h, --help` and `--yes` without `[=true|false]`. `kubehenge completion` is described in Kubehenge's words.
- The commands that make release keys and indexes (`release keygen`, `sign`, `index` and `renew`) are left out of the help. They still run.
- A command given the wrong arguments says what it takes and prints its usage line. `kubehenge login` refuses an address that is none before it looks at the credentials.
- The flags of `kubehenge serve` have one short sentence each. The detail is in `kubehenge serve --help` and the docs.

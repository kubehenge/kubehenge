### Changed

- `kubehenge template` takes the API token from `--token-file` as well as `KUBEHENGE_PROXMOX_TOKEN`, as `kubehenge login` does, and its help says so.
- `kubehenge diagnose NAME` takes the cluster's name, with `-n` for a name two namespaces share, and downloads the interface's bundle as the user `kubehenge login` signed in. With `--kubeconfig`, for when the interface is down, it reads the management cluster directly and needs `-n`. It no longer takes `<namespace>/<cluster>`, nor reads `KUBECONFIG`.
- Help screens show `-h, --help` and `--yes` without `[=true|false]`. `kubehenge completion` is described in Kubehenge's words.
- The commands that make release keys and indexes (`release keygen`, `sign`, `index` and `renew`) are left out of the help. They still run.
- A command given the wrong arguments says what it takes and prints its usage line. `kubehenge login` refuses an address that is none before it looks at the credentials.
- The flags of `kubehenge serve` have one short sentence each. The detail is in `kubehenge serve --help` and the docs.

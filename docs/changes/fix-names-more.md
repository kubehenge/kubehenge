### Fixed

- **Backup targets and identity providers:** endpoint and issuer URLs are checked alike on every path, by the chart's pattern and length. A backup prefix folder may not start with a dot.
- **Identity providers:** claim names such as URLs or `realm-roles` now work in Flux's web sign-in. A claim name with `]`, a comma or white space is refused everywhere.
- **Worker pools:** a label or taint key prefix must be a DNS name. Adding a pool counts the node name prefix, so the form refuses a name that is too long.
- **Clusters and certificates:** deleting a cluster that is restoring etcd or upgrading Talos is refused through kubectl too. Host names with capitals or a trailing dot are accepted everywhere.
- **Interface address:** with ACME on, an address without a dot is refused. A name in other letters is told to use punycode.

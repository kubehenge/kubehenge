### Fixed

- **Secrets labelled for a cluster:** the controller now records them, so the interface lists them and a spec export or backup holds them. It read its record through a cache that cannot see a cluster's namespace, and logged an error every few seconds.
- **Extension certificate:** the certificate of the Cluster API extension has a subject, so cert-manager no longer warns that it is issued with an empty issuer name.

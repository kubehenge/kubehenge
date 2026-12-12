### Added

- **Setup:** the egress proxy choice says that add-ons do not trust the proxy's CA.
- **Clusters:** a GitOps repository over SSH behind a proxy gets a warning, as SSH does not go through the proxy.

### Changed

- **Setup:** the proxy exceptions hint names the management nodes' network, and the docs say workload cluster networks must be listed.
- **Docs:** the release mirror, the Talos image factory, the cert-manager chart and template build sources are said to need GitHub or the proxy, and an upgrade without either uses the shell.

### Fixed

- **Template builds:** the Sigstore check of kubeadm templates goes through the saved proxy and trusts the Site CA.
- **Proxy errors:** an unknown certificate authority or a refusing proxy fails at once and says to check the proxy and Site CA, in downloads and the installer too.
- **Flux:** its web sign-in with an external identity provider goes through the cluster's proxy.

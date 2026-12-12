### Fixed

- **RKE2 and k3s:** nodes behind a proxy now set it up before they download their release, so the download goes through it.
- **kubeadm and Talos:** the API server gets the cluster's proxy, so OpenID Connect discovery behind a proxy works.

### Added

- **Setup and `kubehenge appliance settings`:** warn when the proxy has credentials, which clusters do not get, or when a mirror host that looks internal is not in the proxy exceptions.
- **Clusters:** the webhook warns when a cluster's own mirror host that looks internal would go through the proxy.

### Fixed

- **Clusters:** clusters such as `web` and `web-ingress` no longer share Secrets. The CA and token Secrets are now `<cluster>.ingress-ca` and `<cluster>.proxmox-token`.
- **Management cluster:** a workload pool over 43 characters is refused at install, in the chart and in the controller, since the clusters' Proxmox VE user IDs would not fit.
- **Clusters:** a cluster whose Proxmox VE user ID reached 65 to 68 characters with the realm now gets a short one. The kube-vip proxy of a 40-character cluster name now fits a label.
- **Certificates:** a domain or add-on host name with capitals or non-ASCII letters is refused with the advice to use lower case and punycode, whichever issuer is chosen.
- **Credentials:** white space around a pasted credential, ACME DNS token or etcd backup access key is removed when it is saved.

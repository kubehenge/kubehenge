### Fixed

- **Certificates:** a control plane of fewer than three machines whose certificates run out within 30 days is no longer told to delete its machine, which destroyed etcd's only copy. The message now says to restart the distribution's server on the node, or to renew with `kubeadm certs renew all`.

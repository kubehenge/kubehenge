### Fixed

- **Certificates:** a control plane of under three machines with certificates expiring soon is no longer told to delete its machine. It is told to restart the server or run `kubeadm certs renew all`.

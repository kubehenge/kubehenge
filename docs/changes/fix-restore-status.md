### Fixed

- **Etcd restore:** a restore that recovery finished or undid after a failure now says which, "etcd was restored, the cluster runs again" or "etcd was not changed, every control plane runs as before".
- **Etcd restore:** a kubeadm, RKE2 or k3s control-plane VM that runs but whose guest agent does not answer is replaced, as one that is off, so it no longer stops the restore.
- **Etcd restore on RKE2 and k3s:** starting the nodes again enables the service the restore had disabled, so a node comes back after a reboot.

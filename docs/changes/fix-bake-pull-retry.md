### Fixed

- **Kubeadm templates:** a dropped connection or a busy registry no longer fails a template bake, because image pulls and signature downloads are tried five times. A bad signature still fails at once.

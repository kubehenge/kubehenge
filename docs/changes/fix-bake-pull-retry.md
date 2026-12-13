### Fixed

- **Kubeadm templates:** a dropped connection or a busy registry no longer fails a template bake, as image pulls and signature fetches are tried five times. A bad signature still fails at once.

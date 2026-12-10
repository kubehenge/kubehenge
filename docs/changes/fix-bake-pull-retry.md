### Fixed

- **Kubeadm templates:** a dropped connection or a busy registry while a template bakes no longer fails the build. Pulling an image and fetching its signature are tried up to five times, and a signature that does not match still fails at once.

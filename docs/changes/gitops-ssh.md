### Changed

- **GitOps:** an SSH repository no longer needs its host keys first. Empty, they are read on first use, and a changed key is named and taken with **Trust new key** or `cluster gitops trust-host-key`.

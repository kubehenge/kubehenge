### Before you upgrade

- **Talos 1.15:** containerd settings in the version 3 form under `/etc/cri/conf.d/` are ignored. Rewrite such files in your node customisation for version 4 before a cluster moves to Talos 1.15.
- **Talos 1.15:** it runs Kubernetes 1.33 and newer. Upgrade a Talos cluster on 1.32 before you move it to Talos 1.15.

### Changed

- Talos clusters and templates default to Talos 1.15.0, and the management cluster moves to it when you next apply it.

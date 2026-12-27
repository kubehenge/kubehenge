### Fixed

- **AI assistants:** private keys inside base64 data and short bearer tokens in an `Authorization` header are now left out. Counts such as `maxTokens: 4096` stay readable.
- **Problem reports:** public API groups, registries, Kubernetes types and Proxmox VE API paths stay readable. An address with a port is now removed.

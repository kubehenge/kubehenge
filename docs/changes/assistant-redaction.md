### Fixed

- **AI assistants:** private keys inside base64 data and short bearer tokens in an `Authorization` header are now left out. Counts such as `maxTokens: 4096` stay readable.
- **AI assistants:** a private key in base64 wrapped over several lines is now left out whole.
- **Problem reports:** a long report now keeps its start and its last log lines, and leaves out older lines in between.
- **Problem reports:** public API groups, registries, Kubernetes types and Proxmox VE API paths stay readable. An address with a port is now removed.

### Added

- AI assistants connect over MCP from one prompt or with an API key, and act within your Proxmox VE rights and your switches. See [AI assistants](assistants.md).
- An assistant asks you in the chat when a decision is missing. You approve or refuse its changes in the interface or with `kubehenge approve`.
- Stop an assistant at once, or mark a cluster [read only for assistants](assistants.md#keep-one-cluster-read-only).
- An assistant can search logs and read a cluster's settings, with secrets left out. The appliance's own reads still work while the management cluster is down.

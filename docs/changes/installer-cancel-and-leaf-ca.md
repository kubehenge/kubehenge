### Changed

- The installer refuses the node's own certificate given as the Proxmox VE CA, and asks for the CA that signed it.
- A cancel during container creation says it was cancelled. The removal hint appears only when the container is still there.

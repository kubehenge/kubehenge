### Fixed

- **Headlamp:** it reaches every cluster's API server without the proxy, and trusts the proxy's certificate for an outside sign-in provider. Headlamp restarts when a cluster's address changes.
- **Setup:** the reach check probes registry-1.docker.io, where images are pulled, not docker.io, and names it in the warning.

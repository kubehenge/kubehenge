### Fixed

- **Logs:** the controller and the web interface write their errors to their logs again, which they have not since 0.6.0.
- **Slow hosts:** the controller gets five minutes to start before it is restarted.
- **Cluster creation:** a new cluster Proxmox VE could not check when it was saved now gets those checks before it is created. A change to one warns that it was not checked.

### Fixed

- **Logs:** the controller and the web interface write their errors to their logs again, which they have not since 0.6.0.
- **Slow hosts:** the controller gets five minutes to start before it is restarted.
- **Cluster creation:** a new cluster saved while Proxmox VE did not answer is now checked before it is created. A change saved then warns that it was not fully checked.
- **Logs:** a node or API that does not answer for a while is no longer logged as an error. A refused token, permission or certificate still is.
- **Volumes:** a released volume on shared storage is deleted again, where it was left behind.
- **Virtual machines:** one deleted while Kubehenge reads the list no longer fails the whole step.

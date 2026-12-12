### Fixed

- **Health:** a volume claim waiting for a volume shows the provisioning failure's reason.
- **Health:** a volume claim whose resize is failing shows "resize failed" with its message.
- **Proxmox VE access:** a token made again by hand is refused with a message to delete it so Kubehenge makes it again.
- **Etcd restore:** the finished message says volume data is not restored and later disks and volumes stay as they are.

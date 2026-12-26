### Fixed

- **Lost hosts:** a VM whose guest agent does not answer no longer delays holding a lost host's machines or reporting storage faults.
- **etcd disk:** a slow etcd member no longer stops the others from being checked.
- **Template builds:** a build is never run twice for the same requests, even when removing them fails. Only the requests a build was started for are cleared.
- **VM firewall:** a VM that is not yet in Proxmox VE's list is looked for again after a few seconds, so its firewall is written once it appears.

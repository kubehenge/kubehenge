### Fixed

- **Lost hosts:** a guest agent that does not answer no longer stops the hold on a lost host's machines or the storage conditions in the same round.
- **etcd disk:** etcd members are read at once, each with its own time limit, so slow members no longer use up the time of the others.
- **Template builds:** a build is never run twice for the same requests, even when removing them fails. Only the requests a build was started for are cleared.
- **VM firewall:** a VM that is not yet in Proxmox VE's list is looked for again after a few seconds, so its firewall is written once it appears.

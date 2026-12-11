### Fixed

- **Lost hosts:** a guest agent that does not answer no longer stops the hold on a lost host's machines or the storage conditions in the same round.
- **etcd disk:** the slow-disk warning stays while any etcd member could not be read, instead of clearing on the members that answered.
- **Template builds:** a build request that arrives while others are taken no longer makes the same build run twice. Only the requests a build was started for are cleared.
- **VM firewall:** a VM that is not yet in Proxmox VE's list is looked for again after a few seconds, so its firewall is written once it appears.

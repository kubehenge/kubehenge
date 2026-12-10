### Fixed

- **Region:** a cluster keeps the Proxmox VE region it was made with after the host joins a cluster. `--region` still overrides it.
- **Firewall lockout check:** where the API is reached through a proxy, on a port other than 8006 or at an address that is no node's, the check warns that it cannot judge and no longer refuses.
- **etcd snapshots:** a snapshot dated ahead of the clock no longer holds back the schedule or takes the place of a real one when pruning.
- **Reboot readiness:** the age of the etcd record is counted on the reading side's own clock, so a management cluster whose clock differs no longer blocks reboots for good. After a restart, a record counts as fresh only once the reader sees it change, within 30 seconds.
- **Sign-in:** a ticket refused within five minutes of a renewal reads as nodes that disagree about the time, not as an ended session.
- **Template builds:** the sweep of leftover builds times each by its node's own clock.
- **Installer:** the Proxmox VE API address field says that port 8006 is used unless one is typed.

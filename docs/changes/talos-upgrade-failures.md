### Fixed

- **Talos upgrades:** a failed node upgrade shows on the Health page, in the cluster's verdict and in notifications, with how to try again.
- **Talos upgrades:** a node that is not Ready after its reboot is uncordoned, so Try again no longer leaves it cordoned.
- **Talos upgrades:** a wait for etcd quorum fails the upgrade after an hour and names the member. A machine that is still joining shows as a wait.
- **Talos upgrades:** the health check no longer replaces a node while it reboots for its upgrade.
- **Talos upgrades:** a failed drain or quorum read counts as a try. A finished install is not repeated after a quorum wait.

### Before you upgrade

- Automatic upgrades' user gets a new role, so this management upgrade needs an administrator. It starts at their next sign-in, or through **Upgrade…** on the Administration page.

### Fixed

- An apply that finds fewer than half of the management node VMs gone makes them again before any version changes. A failure leaves the versions as they were.
- Automatic upgrades can make a lost management node VM again. Their user gets `Sys.Modify` on `/`, which also [changes datacenter settings](upgrading.md#what-the-appliance-keeps).

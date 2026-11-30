### Added

- **`kubehenge cluster list`:** a NODES column, `--node` to show one Proxmox VE node's clusters, and `-o yaml`.
- **`kubehenge appliance status`:** it shows the management cluster and when the interface certificate expires.
- **`kubehenge appliance ready-for-reboot`:** it lists every node with its state and the reason it must wait.

### Changed

- **`kubehenge cluster upgrade`:** a missing `--version` says the command to run. `pool add` works as `pool set`.
- **`kubehenge release` and `template`:** a missing kubeconfig says to set KUBECONFIG, without client-go's advice.
- **`kubehenge appliance activity`:** times show as the interface does, in local time.
- **`kubehenge appliance health`:** off the appliance it says to run it there or pass `--cert`.
- **`kubehenge cluster export`:** a spec without Secrets starts with "# Secrets: none".

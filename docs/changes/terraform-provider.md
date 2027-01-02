### Added

- **Terraform/OpenTofu:** a provider with one resource, `kubehenge_cluster`, creates, changes, imports and deletes clusters through the interface with a Proxmox VE API token.
- **Terraform/OpenTofu:** the plan shows Kubehenge's warnings, and which changes replace nodes. A failed or stopped apply never deletes a cluster that exists.

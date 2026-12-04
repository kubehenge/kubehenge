### Fixed

- A node's memory bar on the health page shows its use as Kubernetes metrics report it, and says so, instead of the VM's figure with the guest's page cache in it. Without metrics it shows the VM's figure, and says that.

- A rollout shows as one change in progress on the health page, with no warnings for the machines being replaced. The cluster's own conditions, the Health tab's count and a leaving node's row follow suit.

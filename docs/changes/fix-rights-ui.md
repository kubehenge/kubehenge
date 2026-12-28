### Fixed

- A backup can be restored from the interface again. The restore account could not list backup deletions, so the workload cluster refused every restore before it began.
- The health page warns when a cluster's autoscaler in the management cluster is not running. The interface had no right to read it, so the warning never showed.
- The health page shows the control plane of a Talos cluster in a namespace the interface does not manage. It showed a refused read there.
- A template built in the interface is offered at once. The interface had no right to write the offer, so it waited for the controller and logged a warning.

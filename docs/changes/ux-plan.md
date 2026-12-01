### Added

- **Plan markers:** a cluster with a waiting plan shows "Plan staged" in the sidebar, and the Pools table shows "Staged:" beside each value a plan changes.
- **Delete pool:** deleting the only worker pool warns in its dialog, and the deleted pool stays in the table marked "Staged: delete".

- **Scale:** reopened with a plan waiting, it marks each staged value, such as "Now 4, staged 5".

### Changed

- **Plan bar:** it sits inside the content column at a steady height, names the first two changes and counts the rest, and the page ends above it.
- **Plan lines:** a pool resize reads "Workers pool: 4 cores to 8 cores", the firewall is one row in words, a new pool's labels and taints are named, and long values show only what changes.
- **Review plan:** more room under the checks, Health reads as a label, and the Change row has no empty circle.

### Fixed

- **Cluster Mesh:** a staged mesh shows its chosen peers, not "no peers".
- **Plan count:** the count equals the lines, and removing a change takes it out of the bar.
- **Switches:** a switch turned on and off again leaves the plan.

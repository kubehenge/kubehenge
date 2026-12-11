### Fixed

- **Cluster delete:** a node-local storage inactive on the owner VM's node, or on an offline node with force, is reported as left behind. The owner VM stays then, so no disk is lost unchecked.
- **Setup:** saving settings no longer fails because a workload storage that was saved earlier is one the signed-in user cannot see. Only a new or changed storage is refused, a saved one is a warning.

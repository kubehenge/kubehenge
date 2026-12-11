### Fixed

- **Cluster delete:** a node-local storage that is inactive on the volume owner's node, or on an offline node with force, is reported as left behind. The owner VM stays then, so no disk is dropped unchecked.

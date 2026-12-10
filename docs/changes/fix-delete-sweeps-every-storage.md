### Fixed

- **Delete:** deleting a cluster now also removes the volumes of its extra StorageClasses on node-local storage. It waits up to 24 hours for a shared storage that is inactive on every node.

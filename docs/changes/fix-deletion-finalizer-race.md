### Fixed

- **Deletion:** a cluster whose deletion raced another controller's finalizer no longer reports a failed removal. Kubehenge reads the cluster again and takes its finalizer off then.

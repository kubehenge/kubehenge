### Fixed

- **Clusters:** a finalizer or an etcd snapshot or defragmentation request added while the controller was writing is no longer dropped. A request made during a run waits for the next run.

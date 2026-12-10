### Fixed

- **Clusters:** a finalizer or an etcd snapshot or defragmentation request added while the controller was writing is no longer dropped. A snapshot or defragmentation request made during a run now waits for the next run instead of being deleted unanswered.

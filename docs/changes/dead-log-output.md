### Fixed

- **Log outputs:** a Loki output that is down or overloaded no longer delays the cluster's own logs by up to ten minutes. Once its queue is full, that output loses lines.

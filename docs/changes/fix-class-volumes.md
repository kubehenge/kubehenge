### Fixed

- **Volumes:** volumes of extra StorageClasses on node-local storage now count for worker placement and the volumes-without-worker report.
- **High availability:** control planes join HA only when the default and every extra class storage are shared, and the HA condition names the local one.

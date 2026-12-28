### Fixed

- Automatic upgrades could never start on a cluster with slow etcd disks, because Kubehenge updated its disk warning at the same moment. They start now.

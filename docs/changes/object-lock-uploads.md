### Fixed

- **Backups:** uploads carry a Content-MD5, which S3 asks for in a bucket with a default object lock retention. Without it etcd snapshots and cluster specs are refused there.

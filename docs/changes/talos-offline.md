### Changed

- **Talos templates build with no network:** the imager, the installer base and the guest agent are downloaded by their digests and checked where the build runs, and the build VM reads them from the same read-only disk as the other templates. It has no network device at any step, so `--bridge`, `--vlan` and the `--build-*` flags, and the build dialog's bridge, VLAN and static address, are gone for Talos too.

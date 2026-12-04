### Changed

- **Templates build with no network:** the imager, the installer base and the guest agent of a Talos template are downloaded by their digests and checked where the build runs, and the build VM reads them from the same read-only disk as the other templates. It has no network device at any step.

### Removed

- **Build network settings:** the setup page's Build bridge, Build VLAN, Build address, Build gateway and Build DNS servers, the matching `template_refresh` options of the module and chart, the `--bridge`, `--vlan` and `--build-*` flags of `kubehenge template`, and the build dialog's bridge, VLAN and static address. A request that still sends one is refused.

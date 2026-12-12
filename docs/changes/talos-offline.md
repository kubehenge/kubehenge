### Changed

- **Templates build with no network:** a Talos template's imager, installer base and guest agent are downloaded by digest and checked where the build runs. The build VM has no network device.

### Removed

- **Build network settings:** the Build bridge, VLAN, address, gateway and DNS settings, the `template_refresh` options and the `kubehenge template` flags for them. A request that sends one is refused.

### Changed

- A new RKE2 or k3s patch works at once. Its checksums are read and pinned on first use, and stay in use after an upgrade of Kubehenge ([how](upgrading.md#releases-kubehenge-does-not-pin)).
- The appliance upgrades from a release list older than 14 days, automatically too, and warns with its date ([details](upgrading.md#the-release-index)).

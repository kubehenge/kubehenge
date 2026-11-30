### Added

- **Roll out now:** a built template moves the clusters on its line to it at once, from the page, `kubehenge template rollout` or an annotation. It waits while one of them is busy.

### Changed

- **Build template:** the Kubernetes version and CPU type are choices, with Other to type a value that is not offered.
- **Next node refresh:** it names the build the move takes when the window opens, not the first one after the current build.
- **Setup:** Cloud-init images start on a storage that allows ISO images alone, where there is one.

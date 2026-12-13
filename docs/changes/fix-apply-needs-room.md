### Fixed

- **Appliance:** an apply, removal or other OpenTofu run that writes state now refuses at once when the disk is too full. It names the free and needed space and the `pct resize` fix.

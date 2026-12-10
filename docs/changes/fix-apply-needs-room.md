### Fixed

- **Appliance:** an apply, removal or other OpenTofu run that writes state now refuses at once when the appliance's disk is too full, naming the free and needed space and the `pct resize` fix, instead of risking a truncated state.

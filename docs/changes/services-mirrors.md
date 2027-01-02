### Added

- **Shared registry:** other clusters can pull images through the services cluster, and fall back to the registry itself when it does not answer.
- **No roll to connect:** Talos nodes take it while they run. Other nodes take it with their next replacement, or at once with `kubehenge cluster apply-services`.

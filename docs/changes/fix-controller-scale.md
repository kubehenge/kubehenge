### Fixed

- **Many clusters:** one cluster whose Proxmox VE or API does not answer no longer holds up the checks and HA of the others. The controller reads machines from its cache.

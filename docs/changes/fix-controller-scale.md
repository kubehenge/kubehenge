### Fixed

- **Many clusters:** one cluster whose Proxmox VE or API does not answer no longer holds up the checks and HA of the others, and the controller reads its machines from its cache instead of the API server on every round. The fleet page shares one round of Proxmox VE reads between a user's tabs for 10 seconds.

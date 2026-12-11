### Fixed

- **Setup:** the appliance's backup job prefers a shared storage on every node over one limited to some nodes, and the install warns where only a limited one is left, since a Proxmox VE HA move of the appliance off those nodes would fail the backup.

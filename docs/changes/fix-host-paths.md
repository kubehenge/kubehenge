### Fixed

- A sign-in cancelled or refused at the identity provider says so. A Proxmox VE outage no longer counts as a failed sign-in.
- A volume holder VM renamed by hand or on a node that is down is found. No second one is made, and none stays behind with the cluster.
- The installer shows why Proxmox VE refuses a container ID, and an interrupted download leaves no temporary directory.
- `kubehenge login` and the sign-in page say what to do for a second factor they cannot take.

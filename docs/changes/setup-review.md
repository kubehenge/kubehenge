### Fixed

- **Upgrade:** `install.sh --upgrade` ends by saying how the management cluster gets upgraded, shows each stage with its time and dates its log. An installed OpenTofu of the same version is kept.
- **Time servers:** an upgrade records the Proxmox VE host's time servers again.
- **Set-up:** it shows what each management VM takes, and the review names the automatic upgrade policy.
- **One node:** a one-node Proxmox VE gets no warning that the API address is one node's.
- **Messages:** privilege and certificate fixes name the user and the appliance's node. A failed sign-in names a second factor only for a realm that requires one.
- **Help popovers:** a switch's help no longer opens with an empty indent.

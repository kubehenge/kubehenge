### Fixed

- **Installer:** a run after an install was cut off before the software went in names the empty container and the `pct destroy` command, instead of failing in the upgrade script with no reason.
- **Installer:** an upgrade cut off while staging no longer applies the stale OpenTofu or Proxmox VE CA files it left, and a failed upgrade script gives its message.
- **Installer:** a run that turns into an upgrade says that `--pve-entry` was ignored, and the saved answers are written by rename so a kill cannot truncate them.
- **Appliance:** a failed rollback keeps the old release set aside so the next start or upgrade undoes it again. The interface shows an upgrade by `install.sh` that was cut off.

### Fixed

- **Notifications:** a warning goes out when the management cluster's admin credentials end within 30 days or have ended.
- **Backups:** the etcd backups' and the backup volume's credentials are renewed daily once under 30 days remain. A failure to renew warns at 14 days.

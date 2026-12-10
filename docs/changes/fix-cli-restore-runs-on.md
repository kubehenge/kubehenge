### Fixed

- **Command line:** when `etcd-backups restore`, `recreate` or `recover` stops waiting early (Ctrl+C, the time limit or a failed status read), the error now says the run goes on in the appliance and points to the interface's Runs page.

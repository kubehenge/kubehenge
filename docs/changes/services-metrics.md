### Added

- **Central metrics and logs:** the services cluster can take other clusters' metrics and logs, each under its namespace and name. Its administrators can read them all.
- **Shared services for new clusters:** one tick in **Add-ons**, or the `sharedServices` variable. A services cluster that is down or full holds up no local logs, metrics or alerts.

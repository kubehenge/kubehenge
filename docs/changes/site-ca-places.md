### Added

- Setup lists where the site CA is in force under its row: the appliance, the management nodes and the workload clusters, each with a state such as "In use" or "From the next apply". A place whose state is unknown is left out.
- Setup status and `kubehenge appliance status` name a management node that refused a host's certificate in the last failed run, such as the TUF repository behind a TLS-inspecting proxy.

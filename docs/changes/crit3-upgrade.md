### Changed

- **Upgrade dialog:** while an upgrade runs, its version reads "upgrading" in place of "running". `kubehenge cluster list` shows the running version, then the one it goes to.
- **Administration, Templates:** Newest marks the newest current build of a line, never an older one. The node field names the nodes that are offline, and the build fields say what they do.
- **Administration, Templates and Certificates:** the demo's times follow the site's zone.
- **Create wizard:** the worker field is labelled Scaling, and a version that is not offered says what is used in its place.
- **Talos:** the release box is shut when nothing newer is on offer.
- **Administration, Activity:** a cluster change lists its settings without a second "changed".

### Fixed

- **Machines:** a resize shows the memory in GiB as the form asks for it.
- **Health:** the dates in the conditions and events read as local dates.

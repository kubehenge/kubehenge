### Changed

- **Upgrade dialog:** while an upgrade runs, its version reads "upgrading" in place of "running". Each check gives a short verdict, and its Info says why and what to do first.
- **Removed APIs:** they are judged against the chosen version, in the CLI too.
- **`kubehenge cluster list`:** shows the running version, then the one it goes to.
- **Administration, Templates:** Newest marks the newest current build of a line, never an older one. The node field names the nodes that are offline, and the build fields say what they do.
- **Administration, Templates and Certificates:** the demo's times follow the site's zone.
- **Create wizard:** the worker field is labelled Scaling, and a version that is not offered says what is used in its place.
- **Create wizard:** a machine field says when the chosen add-ons raise its least memory or cores.
- **Create wizard:** Confirm says the backups and snapshots will not run without a key, and its links open the key field.
- **Talos:** the release box is shut when nothing newer is on offer.
- **Administration, Activity:** a cluster change lists its settings without a second "changed".

### Fixed

- **Machines:** a resize shows the memory in GiB as the form asks for it.
- **Health:** the dates in the conditions and events read as local dates.

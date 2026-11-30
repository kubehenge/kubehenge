### Fixed

- **Node OS templates after 0.5.9:** clusters made before 0.5.9 could not scale, upgrade or replace machines, as their templates need new tags. The controller now builds a missing template line itself.
- **Template healing:** it builds one line at a time, with the settings of the pool's newest build, and retries a failed build later.
- **Cluster Health:** it says when machine changes wait for a template, and whether that build runs or failed and why.
- **Templates page:** a template whose tags name no line shows as an unused old build, no longer as Talos Linux, and keeps Delete.
- **Template build failures:** the text says in plain words what the log excerpt holds.

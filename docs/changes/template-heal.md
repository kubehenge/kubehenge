### Fixed

- **Node OS templates after 0.5.9:** clusters made before 0.5.9 could no longer scale, upgrade or replace machines after the upgrade, because the templates they need carry new tags. The controller now builds a missing template line on its own, one build at a time, with the settings of the newest build in the pool. A failed build is retried later. The cluster's Health says that machine changes wait for the template, and whether it is building or failed and why.
- **Templates page:** a template whose tags name no line shows as an old build that is not used, no longer as Talos Linux, and keeps Delete.
- **Template build failures:** the text says in plain words what the log excerpt holds.

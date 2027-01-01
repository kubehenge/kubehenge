### Before you upgrade

- Remove any value you set under `addons.headlamp`, which Kubehenge's chart now refuses: Headlamp's pin moved into a plugin file that ships in the chart.

### Changed

- Headlamp's chart and image versions come from a plugin file bundled with Kubehenge. Clusters keep the versions they run.

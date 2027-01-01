### Before you upgrade

- Remove any value you set under `addons.certManager`, `kyverno`, `kyvernoPolicies`, `monitoring`, `loki` or `alloy`. Their pins moved into plugin files, and the chart refuses them.

### Changed

- cert-manager, Kyverno, monitoring and logs take their versions from plugin files bundled with Kubehenge. Clusters keep the versions they run.

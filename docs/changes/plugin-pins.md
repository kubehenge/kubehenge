### Before you upgrade

- Remove any value you set under `addons.certManager`, `addons.kyverno` or `addons.kyvernoPolicies`. Kubehenge's chart now refuses them, since their pins moved into plugin files.

### Changed

- cert-manager's and Kyverno's versions come from plugin files bundled with Kubehenge. Clusters keep the versions they run.

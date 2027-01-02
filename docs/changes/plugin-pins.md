### Before you upgrade

- Remove any value you set under `addons.certManager`, `kyverno`, `kyvernoPolicies`, `monitoring`, `loki` or `alloy`. Their pins moved into plugin files.
- The same goes for `addons.velero`, `argocd`, `istio`, `istioBase`, `istioCNI` and `istioZtunnel`. The chart refuses each of these values and names the plugin file.
- The same goes for `addons.rancher`, `metallb` and `fluxOperator`.

### Changed

- The add-ons named above take their versions from plugin files bundled with Kubehenge. Clusters keep the versions they run.

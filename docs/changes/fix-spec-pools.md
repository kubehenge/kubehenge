### Fixed

- A cluster made again from its spec now keeps every worker pool and the control plane's own settings. Before, only the first pool came back, without most of its settings.
- A cluster can now be made again from its spec in a new namespace, with its Secrets. Node customisation may also name a Secret that the file holds.
- Each cluster's saved spec now reaches the backup target. Since 0.5.0, none had been stored there.
- A refusal for a missing ConfigMap now says to apply it with `kubectl` first.

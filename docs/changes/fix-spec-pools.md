### Fixed

- A cluster made again from its spec now keeps every worker pool and the control plane's own settings. Before, only the first pool came back, without its size, labels and taints.
- A cluster can now be made again from its spec in a new namespace, with its Secrets. Node customisation may also name a Secret that the file holds.
- A refusal for a missing ConfigMap now says to apply it with `kubectl` first.

### Fixed

- A cluster made again from its spec now keeps every worker pool and the control plane's own settings. Before, only the first pool came back, without its size, labels and taints.

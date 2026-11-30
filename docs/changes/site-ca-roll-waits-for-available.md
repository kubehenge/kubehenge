### Changed

- The site CA roll frees a cluster's place only once the cluster is available. A cluster that has held its place for over an hour shows as slow in its `SiteCARoll` condition, in the interface and in `kubehenge appliance status`, and keeps its place. Once a cluster has been available after its roll, it holds no place again until the next site CA, even if it later becomes unavailable for another reason.

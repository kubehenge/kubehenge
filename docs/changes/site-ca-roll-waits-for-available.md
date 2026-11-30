### Changed

- **Site CA roll:** a cluster frees its place only once it is available. One that holds its place for over an hour shows as slow in its `SiteCARoll` condition, in the interface and in `kubehenge appliance status`, and keeps its place. Once available after its roll, a cluster holds no place again until the next site CA, even if it later becomes unavailable.

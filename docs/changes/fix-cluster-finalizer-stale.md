### Fixed

- **Cluster deletion:** taking Kubehenge's finalizers off a cluster no longer puts back one that Cluster API had already removed, which the API server refused and which held the deletion up.
